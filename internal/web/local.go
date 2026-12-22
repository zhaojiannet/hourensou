package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// Ops 是设置页、任务修改要用到的、页面服务以外的操作，由 hourensou serve 接上。
type Ops struct {
	// EditTask 改任务：标成完成又挂着提交时，要跟命令行一样交给「上线后自动完成」处理
	EditTask  func(id int64, p store.Patch) error
	ReviewNow func()
	// PasswordSet 表示插件设置里填了页面密码（关掉密码后 Server.password 为空，靠它区分「没设」和「关了」）
	PasswordSet bool
	// Connections 查本机 gh、cf 的登录状态。推送、构建次数都靠这两个命令的登录状态读，不另存令牌
	Connections func(ctx context.Context) (gh, cf CLIStatus)
	// Summarize 让后台过 delay 马上整理这个对话文件，钩子通过 /api/summarize 调
	Summarize func(transcript string, delay time.Duration, end bool)
	// Untranslated 返回还有几条内容没翻译，设置页显示
	Untranslated func() (int, error)
}

// CLIStatus 是一个命令行工具在本机装了没有、登录了没有。
type CLIStatus struct {
	Installed, LoggedIn bool
	// Workers、Err 只对 cf 有：连上构建的 Worker 个数、最近一次查 Worker 失败的原因
	Workers int
	Err     string
	// Repos 只对 gh 有：读了哪几个仓库的推送记录
	Repos []string
}

// localRequest 判断请求是不是这台电脑上的浏览器发来的：设置和修改只给本机用，从局域网打开时看不到。
// 来源地址要是本机的地址；Host 也要是本机的名字或地址，挡住把别的域名解析到本机地址、借浏览器访问的做法。
func localRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ownIP(ip) {
		return false
	}
	h := r.Host
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" {
		return true
	}
	hip := net.ParseIP(h)
	return hip != nil && ownIP(hip)
}

// shareHost 是给同事用的主机名和端口：从局域网打开时就是地址栏里的；本机打开时换成本机的局域网地址，没连局域网时为空
func (s *Server) shareHost(r *http.Request) string {
	if !s.isLocal(r) {
		return r.Host
	}
	ip := lanIP()
	if ip == "" {
		return ""
	}
	if _, port, err := net.SplitHostPort(r.Host); err == nil {
		return net.JoinHostPort(ip, port)
	}
	return ip
}

// lanIP 取本机在局域网里的 IPv4 地址。跳过点对点的网卡：VPN 的地址同事一般连不到
func lanIP() string {
	ifs, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
				return n.IP.String()
			}
		}
	}
	return ""
}

func ownIP(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// sameOrigin 只接受本页面提交的表单，挡住别的网站借本机浏览器代发。
func sameOrigin(r *http.Request) bool {
	u, err := url.Parse(r.Header.Get("Origin"))
	return err == nil && u.Host != "" && u.Host == r.Host
}

// summarizeNow 给本机的钩子用，不给浏览器：浏览器发 POST 一定带 Origin，带了就拒，别的网页借浏览器也调不到
func (s *Server) summarizeNow(w http.ResponseWriter, r *http.Request) {
	if !s.isLocal(r) || r.Header.Get("Origin") != "" || s.Ops.Summarize == nil {
		http.NotFound(w, r)
		return
	}
	var in struct {
		Transcript string `json:"transcript"`
		DelaySec   int    `json:"delay"`
		End        bool   `json:"end"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || in.DelaySec < 0 || in.DelaySec > 60 {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.Ops.Summarize(in.Transcript, time.Duration(in.DelaySec)*time.Second, in.End)
	w.WriteHeader(http.StatusNoContent)
}

// local 包住只给本机用的页面：不是本机就当没有这个页面；提交还要来自本页面。
func (s *Server) local(h langHandler) langHandler {
	return func(w http.ResponseWriter, r *http.Request, l *Lang) {
		if !s.isLocal(r) {
			s.notFound(w, r, l)
			return
		}
		if r.Method == http.MethodPost {
			if !sameOrigin(r) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
		}
		h(w, r, l)
	}
}

type projRow struct {
	Root, Base, Name string
	Excluded         bool
}

type corrView struct {
	ID                               int64
	At, Project, Before, After, Note string
}

type privView struct {
	ID             int64
	Title, Project string
}

type langOpt struct {
	Code, Name, HTML string
	On               bool
}

// 设置页数值的上限，保存时的校验和表单的 max 共用
const (
	maxIdle = 60
	maxPort = 65535
)

type settingsPage struct {
	// Notice、Error 显示在 At 那一节里：保存后页面滚到那一节，放在页顶会看不到
	Notice, Error, At string
	GH, CF            CLIStatus
	Port              int
	MaxIdle, MaxPort  int
	PasswordSet       bool
	Password          bool
	// Included 是显示的项目，Excluded 是隐藏的，页面上默认折叠
	Included, Excluded []projRow
	Off                bool
	Model              string
	Models             []string
	Idle               int
	ReviewHour         int
	Hours              []int
	Jobs               []string
	Corrections        []corrView
	LangOpts           []langOpt
	DefaultLang        string
	Translate          bool
	TrModel            string
	Private            []privView
	Labels             []store.Label
	DoneDays           int
	// Untranslated 小于 0 表示数不出来
	Untranslated int
	// CorrOpen 为真时纠正记录展开：刚删了一条，可能还要接着删
	CorrOpen   bool
	ImagesOn   bool
	ImageCount int
	ImageMB    string
	KeepDays   int
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	p := settingsPage{At: q.Get("at"), Error: q.Get("err"), MaxIdle: maxIdle, MaxPort: maxPort}
	if k := q.Get("ok"); k != "" {
		p.Notice = l.T("set_ok_" + k)
	}
	p.CorrOpen = q.Get("ok") == "correction"
	if err := s.settingsProjects(&p, cfg); err != nil {
		s.fail(w, err)
		return
	}
	labels, err := s.st.Labels()
	if err != nil {
		s.fail(w, err)
		return
	}
	p.Labels = labels
	if s.Ops.Connections != nil {
		p.GH, p.CF = s.Ops.Connections(r.Context())
	}
	p.Off, p.Model, p.Models, p.Idle, p.ReviewHour = cfg.SummarizeOff, cfg.SummarizeModel(), config.Models, cfg.Idle(), cfg.Review()
	for h := range 24 {
		p.Hours = append(p.Hours, h)
	}
	p.Jobs = jobLines(paths.ServeLog(s.dataDir), 20)
	on := cfg.Enabled()
	for _, code := range langCodes {
		o := s.langs[code]
		p.LangOpts = append(p.LangOpts, langOpt{Code: code, Name: o.Name, HTML: o.HTML, On: slices.Contains(on, code)})
	}
	p.DefaultLang, p.Translate, p.TrModel, p.Untranslated, p.DoneDays = cfg.Default(), cfg.Translate, cfg.TranslateWith(), -1, store.DoneDays
	if cfg.Translate && s.Ops.Untranslated != nil {
		if n, err := s.Ops.Untranslated(); err == nil {
			p.Untranslated = n
		}
	}
	if err := s.settingsCorrections(&p, cfg, l); err != nil {
		s.fail(w, err)
		return
	}
	n, size, err := s.imageUsage()
	if err != nil {
		s.fail(w, err)
		return
	}
	p.ImagesOn, p.ImageCount, p.ImageMB, p.KeepDays = !cfg.NoImages, n, strconv.FormatFloat(float64(size)/(1<<20), 'f', 1, 64), int(KeepDoneImages/(24*time.Hour))
	p.Port, p.PasswordSet, p.Password = cfg.Port, s.Ops.PasswordSet, !cfg.NoPassword
	s.render(w, r, l, http.StatusOK, "settings", l.T("settings"), "settings", p)
}

func (s *Server) settingsProjects(p *settingsPage, cfg config.Config) error {
	roots, err := s.st.Projects()
	if err != nil {
		return err
	}
	for _, x := range cfg.Exclude {
		if !slices.Contains(roots, x) {
			roots = append(roots, x)
		}
	}
	slices.Sort(roots)
	for _, root := range roots {
		row := projRow{Root: root, Base: filepath.Base(root), Name: cfg.Names[root], Excluded: cfg.Excluded(root)}
		if row.Excluded {
			p.Excluded = append(p.Excluded, row)
		} else {
			p.Included = append(p.Included, row)
		}
	}
	tasks, err := s.st.Tasks("")
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Private && t.Status != store.Cancelled {
			p.Private = append(p.Private, privView{ID: t.ID, Title: t.Title, Project: cfg.Name(t.Project)})
		}
	}
	return nil
}

func (s *Server) settingsCorrections(p *settingsPage, cfg config.Config, l *Lang) error {
	cs, err := s.st.Corrections(100)
	if err != nil {
		return err
	}
	for _, c := range cs {
		p.Corrections = append(p.Corrections, corrView{ID: c.ID, At: MDHM(time.Unix(c.At, 0).In(s.now().Location())),
			Project: cfg.Name(c.Project), Before: statusLabels(l, c.Before), After: statusLabels(l, c.After), Note: c.Note})
	}
	return nil
}

// stageValue 是阶段在表单和纠正记录里的写法，开发中存成空串，表单里要有个值
func stageValue(g store.Stage) string {
	if g == store.Dev {
		return "dev"
	}
	return string(g)
}

func statusLabel(l *Lang, st store.Status) string {
	if st == store.Cancelled {
		return l.T("st_cancelled")
	}
	return l.T(kindOf(st))
}

// statusLabels 把纠正记录里的状态、阶段代码换成页面语言的叫法。记录里存代码，是因为它还要原样交给整理用的 Claude。
func statusLabels(l *Lang, s string) string {
	for _, st := range store.Statuses {
		s = strings.ReplaceAll(s, "」"+string(st), "」"+statusLabel(l, st))
	}
	for _, g := range []store.Stage{store.Verify, store.Commit, store.Push, store.Deploy, store.Failed} {
		s = strings.ReplaceAll(s, "·"+string(g), "·"+l.T("stage_"+string(g)))
	}
	return s
}

// jobLines 从页面服务的日志末尾取最近 n 行后台整理、复查、翻译的记录，新的在前。
func jobLines(path string, n int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const tail = 256 << 10
	if fi, err := f.Stat(); err == nil && fi.Size() > tail {
		f.Seek(-tail, io.SeekEnd)
	}
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		// 日志行是「2026/12/02 09:31:02 summarize …」，时间占前 20 个字
		if len(line) > 20 && (strings.HasPrefix(line[20:], "summarize") || strings.HasPrefix(line[20:], "review") || strings.HasPrefix(line[20:], "close") || strings.HasPrefix(line[20:], "translate")) {
			out = append(out, line)
		}
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	slices.Reverse(out)
	return out
}

// back 回到设置页的 at 那一节，ok、errText 显示在那一节里
func (s *Server) back(w http.ResponseWriter, r *http.Request, l *Lang, at, ok, errText string) {
	q := url.Values{"at": {at}}
	if ok != "" {
		q.Set("ok", ok)
	}
	if errText != "" {
		q.Set("err", errText)
	}
	http.Redirect(w, r, l.Base()+"/settings?"+q.Encode()+"#"+at, http.StatusSeeOther)
}

func (s *Server) saveAccess(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	port, err := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("port")))
	if err != nil || port < 1 || port > maxPort {
		s.back(w, r, l, "access", "", l.T("set_bad_port", "max", maxPort))
		return
	}
	cfg.Port = port
	cfg.NoPassword = r.PostForm.Get("password") != "on"
	s.saveBack(w, r, l, cfg, "access", "access")
}

func (s *Server) saveProjects(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	f := r.PostForm
	cfg.Exclude = nil
	cfg.Names = map[string]string{}
	for _, root := range f["root"] {
		if f.Get("include:"+root) != "on" {
			cfg.Exclude = append(cfg.Exclude, root)
		}
		if n := strings.TrimSpace(f.Get("name:" + root)); n != "" && n != filepath.Base(root) {
			cfg.Names[root] = n
		}
	}
	s.saveBack(w, r, l, cfg, "projects", "projects")
}

// saveLabels 给来源改名：已有任务一起改，并记进设置，后台整理以后记成旧名的也换成新名
func (s *Server) saveLabels(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	f := r.PostForm
	for _, old := range f["label"] {
		name := strings.TrimSpace(f.Get("name:" + old))
		if name == "" || name == old {
			continue
		}
		if err := s.st.RenameSource(old, name); err != nil {
			s.back(w, r, l, "labels", "", err.Error())
			return
		}
		cfg.Rename(old, name)
	}
	s.saveBack(w, r, l, cfg, "labels", "labels")
}

// picks 是来源列表里勾选的名字，去掉重复
func picks(r *http.Request) []string {
	var out []string
	for _, n := range r.PostForm["pick"] {
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// mergeLabels 把勾选的来源都改成 keep，跟改名一样记进设置
func (s *Server) mergeLabels(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	names, keep := picks(r), r.PostForm.Get("keep")
	if len(names) < 2 || !slices.Contains(names, keep) {
		s.back(w, r, l, "labels", "", l.T("set_label_merge_bad"))
		return
	}
	for _, old := range names {
		if old == keep {
			continue
		}
		if err := s.st.RenameSource(old, keep); err != nil {
			s.back(w, r, l, "labels", "", err.Error())
			return
		}
		cfg.Rename(old, keep)
	}
	s.saveBack(w, r, l, cfg, "labels", "labels_merged")
}

// deleteLabels 清掉已有任务上勾选的来源，并记进设置，后台整理以后不再记这些名字
func (s *Server) deleteLabels(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	names := picks(r)
	if len(names) == 0 {
		s.back(w, r, l, "labels", "", l.T("set_label_delete_bad"))
		return
	}
	for _, n := range names {
		if err := s.st.ClearSource(n); err != nil {
			s.back(w, r, l, "labels", "", err.Error())
			return
		}
		cfg.Drop(n)
	}
	s.saveBack(w, r, l, cfg, "labels", "labels_deleted")
}

// deleteProject 只删隐藏的项目：删除不能恢复，也永远不再记录，显示中的项目要先隐藏才能删
func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	root := r.PostForm.Get("root")
	if !cfg.Excluded(root) {
		http.Error(w, "only excluded projects can be deleted", http.StatusBadRequest)
		return
	}
	if err := s.st.DeleteProject(root); err != nil {
		s.fail(w, err)
		return
	}
	cfg.Exclude = slices.DeleteFunc(cfg.Exclude, func(x string) bool { return x == root })
	if !slices.Contains(cfg.Deleted, root) {
		cfg.Deleted = append(cfg.Deleted, root)
	}
	delete(cfg.Names, root)
	s.sweepImages()
	s.saveBack(w, r, l, cfg, "projects", "project_deleted")
}

func (s *Server) saveSummarize(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	f := r.PostForm
	idle, err1 := strconv.Atoi(f.Get("idle"))
	hour, err2 := strconv.Atoi(f.Get("review_hour"))
	if err1 != nil || idle < 1 || idle > maxIdle || err2 != nil || hour < 0 || hour > 23 || !slices.Contains(config.Models, f.Get("model")) {
		s.back(w, r, l, "summarize", "", l.T("set_bad_value"))
		return
	}
	cfg.SummarizeOff = f.Get("on") != "on"
	cfg.Model, cfg.IdleMinutes, cfg.ReviewHour = f.Get("model"), idle, &hour
	s.saveBack(w, r, l, cfg, "summarize", "summarize")
}

func (s *Server) saveLangs(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	f := r.PostForm
	var on []string
	for _, code := range langCodes {
		if slices.Contains(f["langs"], code) {
			on = append(on, code)
		}
	}
	def, model := f.Get("default"), f.Get("tr_model")
	switch {
	case len(on) == 0:
		s.back(w, r, l, "langs", "", l.T("set_langs_none"))
		return
	case !slices.Contains(on, def):
		s.back(w, r, l, "langs", "", l.T("set_lang_not_on"))
		return
	case !slices.Contains(config.Models, model):
		s.back(w, r, l, "langs", "", l.T("set_bad_value"))
		return
	}
	cfg.UILangs, cfg.MainLang, cfg.Translate, cfg.TranslateModel = on, def, f.Get("translate") == "on", model
	// 取消勾选了正在用的语言时，回到默认语言的设置页
	if !slices.Contains(on, l.Code) {
		l = s.langs[def]
	}
	s.saveBack(w, r, l, cfg, "langs", "langs")
}

func (s *Server) reviewNow(w http.ResponseWriter, r *http.Request, l *Lang) {
	if s.Ops.ReviewNow != nil {
		s.Ops.ReviewNow()
	}
	s.back(w, r, l, "summarize", "review", "")
}

func (s *Server) deleteCorrection(w http.ResponseWriter, r *http.Request, l *Lang) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.notFound(w, r, l)
		return
	}
	if err := s.st.DeleteCorrection(id); err != nil {
		s.fail(w, err)
		return
	}
	s.back(w, r, l, "summarize", "correction", "")
}

func (s *Server) saveImages(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	cfg.NoImages = r.PostForm.Get("on") != "on"
	s.saveBack(w, r, l, cfg, "images", "images_on")
}

// clearImages 马上清理所有已完成任务的反馈图片，不等 KeepDoneImages
func (s *Server) clearImages(w http.ResponseWriter, r *http.Request, l *Lang) {
	if _, err := s.ClearImages(s.now()); err != nil {
		s.fail(w, err)
		return
	}
	s.back(w, r, l, "images", "images", "")
}

type opt struct {
	Value, Label string
	Selected     bool
}

type editPage struct {
	ID                                             int64
	Project, Task                                  string
	Title, WaitNote, Todo, Start, Due, Note, Error string
	Sources                                        []string
	// Known 是用过的来源，给输入时提示；Quick 是其中用得最多的几个，列在输入框下面点一下就加
	Known, Quick     []opt
	Progress         int
	Private          bool
	Statuses, Stages []opt
	WaitTask         string
	Unwait           bool
	Was              map[string]string
}

// quickSources 是编辑页来源输入框下面直接列出的已有来源个数
const quickSources = 10

func (s *Server) editForm(l *Lang, cfg config.Config, t store.Task) (*editPage, error) {
	f := &editPage{ID: t.ID, Project: cfg.Name(t.Project), Task: t.Title, Title: t.Title, WaitNote: t.WaitNote, Todo: t.Todo,
		Start: t.PlanStart, Due: t.Due, Progress: t.Progress, Private: t.Private}
	f.setStatus(l, t.Status)
	f.setStage(l, t.Stage)
	f.Was = map[string]string{"title": t.Title, "source": t.Source, "status": string(t.Status), "stage": stageValue(t.Stage), "progress": strconv.Itoa(t.Progress),
		"wait": t.WaitNote, "todo": t.Todo, "start": t.PlanStart, "due": t.Due, "private": onOff(t.Private)}
	if t.WaitTask != 0 {
		target, err := s.st.Task(t.WaitTask)
		if err != nil {
			return nil, err
		}
		f.WaitTask = "#" + strconv.FormatInt(target.ID, 10) + " " + target.Title
	}
	labels, err := s.st.Labels()
	if err != nil {
		return nil, err
	}
	for _, lb := range labels {
		f.Known = append(f.Known, opt{Value: lb.Name})
	}
	f.setSources(store.SplitSources(t.Source))
	return f, nil
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return ""
}

func (f *editPage) setSources(names []string) {
	f.Sources = names
	for i := range f.Known {
		f.Known[i].Selected = slices.Contains(names, f.Known[i].Value)
	}
	f.Quick = f.Known[:min(len(f.Known), quickSources)]
}

// formSources 收齐表单里的来源：每个标签一个 source 字段，输入框里还没按回车的字也叫 source
func formSources(f url.Values) []string {
	return store.SplitSources(strings.Join(f["source"], store.SourceSep))
}

func (f *editPage) setStatus(l *Lang, cur store.Status) {
	f.Statuses = nil
	for _, st := range store.Statuses {
		f.Statuses = append(f.Statuses, opt{Value: string(st), Label: statusLabel(l, st), Selected: st == cur})
	}
}

// setStage 列出能手工选的阶段；程序设的阶段（待推送、待上线）只在当前就是它时列出，原样提交不会改掉
func (f *editPage) setStage(l *Lang, cur store.Stage) {
	f.Stages = nil
	for _, g := range []store.Stage{store.Dev, store.Verify, store.Commit, store.Push, store.Deploy, store.Failed} {
		if g == cur || !slices.Contains([]store.Stage{store.Push, store.Deploy, store.Failed}, g) {
			f.Stages = append(f.Stages, opt{Value: stageValue(g), Label: l.T("stage_" + stageValue(g)), Selected: g == cur})
		}
	}
}

func (s *Server) taskURL(l *Lang, id int64) string {
	return l.Base() + "/task/" + strconv.FormatInt(id, 10)
}

func (s *Server) editGet(w http.ResponseWriter, r *http.Request, l *Lang) {
	t, ok := s.pathTask(w, r, l)
	if !ok {
		return
	}
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	e, err := s.editForm(l, cfg, t)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, l, http.StatusOK, "edit", l.T("edit_page"), "board", e)
}

func (s *Server) editTask(w http.ResponseWriter, r *http.Request, l *Lang) {
	t, ok := s.pathTask(w, r, l)
	if !ok {
		return
	}
	f := r.PostForm
	// 出错时带着刚填的内容重新显示表单，不让用户重填
	fail := func(msg string) {
		cfg, ok := s.config(w)
		if !ok {
			return
		}
		e, err := s.editForm(l, cfg, t)
		if err != nil {
			s.fail(w, err)
			return
		}
		e.Title, e.WaitNote, e.Todo, e.Start, e.Due, e.Note = f.Get("title"), f.Get("wait"), f.Get("todo"), f.Get("start"), f.Get("due"), f.Get("note")
		e.Private, e.Error = f.Get("private") == "on", msg
		e.Unwait = f.Get("unwait") == "on"
		e.setSources(formSources(f))
		for k := range e.Was {
			if f.Has("was_" + k) {
				e.Was[k] = f.Get("was_" + k)
			}
		}
		if v, err := strconv.Atoi(f.Get("progress")); err == nil {
			e.Progress = v
		}
		if st, err := store.ParseStatus(f.Get("status")); err == nil {
			e.setStatus(l, st)
		}
		if g, err := store.ParseStage(f.Get("stage")); err == nil {
			e.setStage(l, g)
		}
		s.render(w, r, l, http.StatusBadRequest, "edit", l.T("edit_page"), "board", e)
	}
	p := store.Patch{By: store.ByManual, Log: strings.TrimSpace(f.Get("note"))}
	changed := func(name, value, cur string) bool {
		if f.Has("was_" + name) {
			cur = f.Get("was_" + name)
		}
		return value != cur
	}
	if v := strings.TrimSpace(f.Get("title")); changed("title", v, t.Title) {
		p.Title = &v
	}
	if v := store.JoinSources(formSources(f)); changed("source", v, t.Source) {
		p.Source = &v
	}
	st, err := store.ParseStatus(f.Get("status"))
	if err != nil {
		fail(err.Error())
		return
	}
	if !changed("status", string(st), string(t.Status)) {
		st = t.Status
	}
	if st == store.Scheduled && f.Get("start") == "" {
		fail(l.T("edit_need_start"))
		return
	}
	if st != t.Status {
		p.Status = &st
	}
	if v := f.Get("stage"); st == store.Doing && v != "" && changed("stage", v, stageValue(t.Stage)) {
		g, err := store.ParseStage(v)
		if err != nil {
			fail(err.Error())
			return
		}
		p.Stage = &g
	}
	if v, err := strconv.Atoi(f.Get("progress")); err == nil && changed("progress", strconv.Itoa(v), strconv.Itoa(t.Progress)) {
		p.Progress = &v
	}
	if v := strings.TrimSpace(f.Get("wait")); st == store.Doing && changed("wait", v, t.WaitNote) {
		p.WaitNote = &v
	}
	if f.Get("unwait") == "on" && st == store.Doing {
		none := int64(0)
		p.WaitTask = &none
	}
	if v := strings.TrimSpace(f.Get("todo")); st == store.Doing && changed("todo", v, t.Todo) {
		p.Todo = &v
	}
	if v := f.Get("start"); changed("start", v, t.PlanStart) {
		p.PlanStart = &v
	}
	if v := f.Get("due"); changed("due", v, t.Due) {
		p.Due = &v
	}
	if v := f.Get("private") == "on"; changed("private", onOff(v), onOff(t.Private)) {
		p.Private = &v
	}
	if st == store.Cancelled && t.CancelReason == "" {
		reason := p.Log
		if reason == "" {
			reason = l.T("edit_cancel_reason")
		}
		p.Reason = &reason
	}
	if err := s.Ops.EditTask(t.ID, p); err != nil {
		fail(err.Error())
		return
	}
	http.Redirect(w, r, s.taskURL(l, t.ID)+"?saved=1", http.StatusSeeOther)
}

// pathTask 取地址里 {id} 那条任务，没有就回 404
func (s *Server) pathTask(w http.ResponseWriter, r *http.Request, l *Lang) (store.Task, bool) {
	id, ok := parseID(r.PathValue("id"))
	t, err := s.st.Task(id)
	if !ok || err != nil {
		s.notFound(w, r, l)
		return t, false
	}
	return t, true
}

func (s *Server) deleteTask(w http.ResponseWriter, r *http.Request, l *Lang) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.notFound(w, r, l)
		return
	}
	if err := s.st.DeleteTask(id); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, l.Base()+"/", http.StatusSeeOther)
}

func (s *Server) mergeTask(w http.ResponseWriter, r *http.Request, l *Lang) {
	id, ok := parseID(r.PathValue("id"))
	into, ok2 := parseID(r.PostForm.Get("into"))
	if !ok || !ok2 {
		s.notFound(w, r, l)
		return
	}
	if err := s.st.MergeTask(id, into); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w, r, l)
			return
		}
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, s.taskURL(l, into)+"?merged=1", http.StatusSeeOther)
}

func (s *Server) publishTask(w http.ResponseWriter, r *http.Request, l *Lang) {
	id, ok := parseID(r.PathValue("id"))
	if !ok {
		s.notFound(w, r, l)
		return
	}
	pub := false
	if err := s.Ops.EditTask(id, store.Patch{Private: &pub, By: store.ByManual}); err != nil {
		s.back(w, r, l, "projects", "", err.Error())
		return
	}
	s.back(w, r, l, "projects", "task", "")
}
