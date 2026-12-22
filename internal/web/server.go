// Package web 是进度页、反馈表单，以及只给本机用的设置页和任务编辑页。
package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"html/template"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed assets
var assetsFS embed.FS

type Server struct {
	st       *store.Store
	dataDir  string
	password string
	build    string
	now      func() time.Time
	langs    map[string]*Lang
	pages    map[string]*template.Template
	// Activity 为 nil 时按项目页不显示提交、推送、构建次数
	Activity *activity.Collector
	Ops      Ops
	// isLocal 默认是 localRequest；测试从本机发请求，换掉它来分别测从局域网打开和在本机打开看到的页面
	isLocal func(*http.Request) bool
	// commitLines 默认是 activity.CommitLines，测试换掉它，不去跑 git
	commitLines func(root, sha string) (int, error)
}

func New(st *store.Store, dataDir, password, build string) (*Server, error) {
	langs, err := loadLangs()
	if err != nil {
		return nil, err
	}
	s := &Server{st: st, dataDir: dataDir, password: password, build: build, now: time.Now, langs: langs,
		pages: map[string]*template.Template{}, isLocal: localRequest, commitLines: activity.CommitLines}
	funcs := template.FuncMap{
		"c": cls, "dot": dotClass, "tag": tagClass, "barFill": barFill, "barTrack": barTrack, "load": loadClass,
		"dict": func(kv ...any) map[string]any {
			m := map[string]any{}
			for i := 0; i+1 < len(kv); i += 2 {
				m[kv[i].(string)] = kv[i+1]
			}
			return m
		},
	}
	for _, page := range []string{"board", "projects", "task", "week", "message", "notfound", "settings", "edit", "visitors"} {
		t, err := template.New(page).Funcs(funcs).ParseFS(templatesFS, "templates/layout.html", "templates/parts.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		s.pages[page] = t
	}
	login, err := template.New("login").Funcs(funcs).ParseFS(templatesFS, "templates/parts.html", "templates/login.html")
	if err != nil {
		return nil, err
	}
	s.pages["login"] = login
	return s, nil
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /favicon.svg", s.asset("favicon.svg"))
	mux.HandleFunc("GET /apple-touch-icon.png", s.asset("apple-touch-icon.png"))
	mux.HandleFunc("GET /static/style.css", s.asset("style.css"))
	mux.HandleFunc("GET /static/app.js", s.asset("app.js"))
	mux.HandleFunc("GET /{$}", s.root)
	mux.HandleFunc("POST /login", s.login)
	mux.HandleFunc("POST /api/summarize", s.summarizeNow)
	mux.HandleFunc("GET /uploads/{name}", s.image)
	for _, code := range langCodes {
		l := s.langs[code]
		base := l.Base()
		mux.HandleFunc("GET "+base+"/{$}", s.withLang(l, s.board))
		mux.HandleFunc("GET "+base+"/by-project", s.withLang(l, s.projects))
		mux.HandleFunc("GET "+base+"/task/{id}", s.withLang(l, s.task))
		mux.HandleFunc("GET "+base+"/week", s.withLang(l, s.week))
		mux.HandleFunc("GET "+base+"/message", s.withLang(l, s.messageForm))
		mux.HandleFunc("POST "+base+"/message", s.withLang(l, s.messagePost))
		mux.HandleFunc("GET "+base+"/message/{id}/edit", s.withLang(l, s.messageEdit))
		mux.HandleFunc("POST "+base+"/message/{id}/edit", s.withLang(l, s.messageUpdate))
		mux.HandleFunc("POST "+base+"/message/{id}/delete", s.withLang(l, s.messageDelete))
		mux.HandleFunc("GET "+base+"/settings", s.withLang(l, s.local(s.settings)))
		mux.HandleFunc("POST "+base+"/settings/projects", s.withLang(l, s.local(s.saveProjects)))
		mux.HandleFunc("POST "+base+"/settings/labels", s.withLang(l, s.local(s.saveLabels)))
		mux.HandleFunc("POST "+base+"/settings/labels/merge", s.withLang(l, s.local(s.mergeLabels)))
		mux.HandleFunc("POST "+base+"/settings/labels/delete", s.withLang(l, s.local(s.deleteLabels)))
		mux.HandleFunc("GET "+base+"/settings/visitors", s.withLang(l, s.local(s.visitors)))
		mux.HandleFunc("POST "+base+"/settings/visitors", s.withLang(l, s.local(s.saveVisitors)))
		mux.HandleFunc("POST "+base+"/settings/project/delete", s.withLang(l, s.local(s.deleteProject)))
		mux.HandleFunc("POST "+base+"/settings/access", s.withLang(l, s.local(s.saveAccess)))
		mux.HandleFunc("POST "+base+"/settings/summarize", s.withLang(l, s.local(s.saveSummarize)))
		mux.HandleFunc("POST "+base+"/settings/review", s.withLang(l, s.local(s.reviewNow)))
		mux.HandleFunc("POST "+base+"/settings/correction/{id}/delete", s.withLang(l, s.local(s.deleteCorrection)))
		mux.HandleFunc("POST "+base+"/settings/images", s.withLang(l, s.local(s.saveImages)))
		mux.HandleFunc("POST "+base+"/settings/images/clear", s.withLang(l, s.local(s.clearImages)))
		mux.HandleFunc("GET "+base+"/task/{id}/edit", s.withLang(l, s.local(s.editGet)))
		mux.HandleFunc("POST "+base+"/task/{id}/edit", s.withLang(l, s.local(s.editTask)))
		mux.HandleFunc("POST "+base+"/task/{id}/delete", s.withLang(l, s.local(s.deleteTask)))
		mux.HandleFunc("POST "+base+"/task/{id}/merge", s.withLang(l, s.local(s.mergeTask)))
		mux.HandleFunc("POST "+base+"/task/{id}/publish", s.withLang(l, s.local(s.publishTask)))
		mux.HandleFunc("POST "+base+"/settings/langs", s.withLang(l, s.local(s.saveLangs)))
		mux.HandleFunc(base+"/", s.withLang(l, s.notFound))
	}
	if s.password == "" {
		return mux
	}
	return s.auth(mux)
}

// health 让钩子确认跑着的是不是当前这版程序、密码设置有没有变：
// 密码改过会被 auth 拦成 401（钩子用 Basic 头带密码）；密码从无到有、从有到无靠 auth 字段看出来。
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"build": s.build, "pid": os.Getpid(), "auth": s.password != ""})
}

func (s *Server) asset(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(assetsFS, "assets/"+name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		switch {
		case strings.HasSuffix(name, ".css"):
			w.Header().Set("Content-Type", "text/css; charset=utf-8")
		case strings.HasSuffix(name, ".js"):
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		case strings.HasSuffix(name, ".svg"):
			w.Header().Set("Content-Type", "image/svg+xml")
		case strings.HasSuffix(name, ".png"):
			w.Header().Set("Content-Type", "image/png")
		}
		// 页面引用时带了 ?v=构建号，换程序后地址会变，所以可以长缓存
		if r.URL.Query().Get("v") != "" {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		w.Write(b)
	}
}

// langCookie 记住上次看的语言，withLang 写、guessLang 读
const langCookie = "lang"

// guessLang 给地址里不带语言的请求选语言：先看 cookie，再看 Accept-Language。
func (s *Server) guessLang(r *http.Request) string {
	cookie := ""
	if c, err := r.Cookie(langCookie); err == nil {
		cookie = c.Value
	}
	cfg, _ := config.Load(s.dataDir)
	return pickLang(cookie, r.Header.Get("Accept-Language"), cfg.Enabled(), cfg.Default())
}

func (s *Server) root(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/"+s.guessLang(r)+"/", http.StatusFound)
}

type langHandler func(w http.ResponseWriter, r *http.Request, l *Lang)

// withLang 打开哪种语言的页面就把这种语言记进 cookie，下次从根地址进来还是它。
// 设置里没勾的语言打不开，换成默认语言的同一页。
func (s *Server) withLang(l *Lang, h langHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if cfg, err := config.Load(s.dataDir); err == nil && !slices.Contains(cfg.Enabled(), l.Code) {
			to := s.langs[cfg.Default()].Base() + strings.TrimPrefix(r.URL.Path, l.Base())
			if r.URL.RawQuery != "" {
				to += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, to, http.StatusSeeOther)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: langCookie, Value: l.Code, Path: "/", MaxAge: 365 * 24 * 3600,
			HttpOnly: true, SameSite: http.SameSiteLaxMode})
		h(w, r, l)
	}
}

type langLink struct {
	Href, Code, HTML, Name string
	Current                bool
}

type layout struct {
	L       *Lang
	Title   string
	Nav     string
	Updated string
	// Pulse 是进度页标题下的今日、总计次数，只有进度页（按状态、按项目）两页有
	Pulse []statGroup
	Build string
	Langs []langLink
	// Local 为真时显示设置入口：只有本机打开时才有
	Local bool
	Body  any
	// Share 是这一页给同事用的地址，本机打开时是局域网地址；为空表示没找到局域网地址
	Share   string
	SharePW bool
	// MsgAt 是反馈最后一次新增或收到回复的时间，比这个浏览器上次打开反馈页时新，就在导航的反馈上亮红点
	MsgAt int64
}

func (s *Server) lastUpdate() (int64, error) {
	cfg, err := config.Load(s.dataDir)
	if err != nil {
		return 0, err
	}
	return s.st.LastUpdate(cfg.Exclude)
}

// noticeParams 是提交后跳回页面时带的一次性提示参数
var noticeParams = []string{"sent", "ok", "err", "saved", "deleted", "locked"}

func (s *Server) render(w http.ResponseWriter, r *http.Request, l *Lang, status int, page, title, nav string, body any) {
	s.renderPulse(w, r, l, status, page, title, nav, body, nil)
}

// renderPulse 跟 render 一样，另外带上进度页标题下、页脚的今日和总计次数
func (s *Server) renderPulse(w http.ResponseWriter, r *http.Request, l *Lang, status int, page, title, nav string, body any, pulse []statGroup) {
	rest := strings.TrimPrefix(r.URL.Path, l.Base())
	q := r.URL.Query()
	// 提交后的提示只在那一次显示，切换语言时不带过去
	for _, k := range noticeParams {
		q.Del(k)
	}
	if enc := q.Encode(); enc != "" {
		rest += "?" + enc
	}
	data := layout{L: l, Title: title, Nav: nav, Build: s.build, Body: body, Local: s.isLocal(r), Pulse: pulse, SharePW: s.password != ""}
	if r.Method == http.MethodGet && !data.Local {
		s.recordVisit(r)
	}
	if host := s.shareHost(r); host != "" {
		data.Share = "http://" + host + l.Base() + rest
	}
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	on := cfg.Enabled()
	for _, code := range on {
		o := s.langs[code]
		data.Langs = append(data.Langs, langLink{Href: o.Base() + rest, Code: code, HTML: o.HTML, Name: o.Name, Current: code == l.Code})
	}
	if t, err := s.lastUpdate(); err == nil && t > 0 {
		at, now := time.Unix(t, 0).In(s.now().Location()), s.now()
		// 标题旁已经写着今天的日期，今天更新的只写时分
		text := MDHM(at)
		if at.Year() == now.Year() && at.YearDay() == now.YearDay() {
			text = at.Format("15:04")
		}
		data.Updated = l.T("updated", "t", text)
	}
	if t, err := s.st.LatestMessageAt(); err == nil {
		data.MsgAt = t
	}
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, "layout", data); err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// snap 取这次请求要用的数据，出错时已经回了 500
func (s *Server) snap(w http.ResponseWriter, l *Lang) (*snapshot, bool) {
	sn, err := s.snapshot(l)
	if err != nil {
		s.fail(w, err)
		return nil, false
	}
	return sn, true
}

// config 读设置，出错时已经回了 500
func (s *Server) config(w http.ResponseWriter) (config.Config, bool) {
	cfg, err := config.Load(s.dataDir)
	if err != nil {
		s.fail(w, err)
		return cfg, false
	}
	return cfg, true
}

// saveBack 存好设置后回到设置页 at 那一节，显示 set_ok_<ok> 那条提示
func (s *Server) saveBack(w http.ResponseWriter, r *http.Request, l *Lang, cfg config.Config, at, ok string) {
	if err := cfg.Save(s.dataDir); err != nil {
		s.fail(w, err)
		return
	}
	s.back(w, r, l, at, ok, "")
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request, l *Lang) {
	s.render(w, r, l, http.StatusNotFound, "notfound", l.T("not_found"), "", nil)
}

func (s *Server) board(w http.ResponseWriter, r *http.Request, l *Lang) {
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	s.renderPulse(w, r, l, http.StatusOK, "board", l.T("board"), "board", sn.board(l), s.pulse(sn, l))
}

func (s *Server) projects(w http.ResponseWriter, r *http.Request, l *Lang) {
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	s.renderPulse(w, r, l, http.StatusOK, "projects", l.T("by_project"), "board", sn.byProject(l), s.pulse(sn, l))
}

// pulse 是进度页的今日、总计次数，没接活动数据时为空
func (s *Server) pulse(sn *snapshot, l *Lang) []statGroup {
	if s.Activity == nil {
		return nil
	}
	return pulseGroups(l, sn.pulse(l))
}

func (s *Server) task(w http.ResponseWriter, r *http.Request, l *Lang) {
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	id, ok := parseID(r.PathValue("id"))
	t, found := sn.byID[id]
	local := s.isLocal(r)
	// 本机能打开不公开、已取消的任务，好在这里改回来
	if !ok || !found || !(sn.shown(t) || local) {
		s.notFound(w, r, l)
		return
	}
	p, err := s.taskPage(sn, l, t)
	if err != nil {
		s.fail(w, err)
		return
	}
	if local {
		p.Local = true
		p.Saved = r.URL.Query().Get("saved") == "1"
		p.Merged = r.URL.Query().Get("merged") == "1"
		p.Merge = sn.mergeTargets(l, t)
	}
	s.render(w, r, l, http.StatusOK, "task", t.Title, "board", p)
}

func (s *Server) week(w http.ResponseWriter, r *http.Request, l *Lang) {
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	monday, err := parseWeek(r.URL.Query().Get("w"), sn.now)
	if err != nil {
		s.notFound(w, r, l)
		return
	}
	p, err := s.weekPage(sn, l, monday)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.render(w, r, l, http.StatusOK, "week", p.Title, "week", p)
}

func (s *Server) messageForm(w http.ResponseWriter, r *http.Request, l *Lang) {
	// 反馈只在页面上看：本机打开这一页就算开发者看到了，提反馈的人那边显示已送达
	if s.isLocal(r) {
		if err := s.st.AckAll(store.ReadOnPage); err != nil {
			s.fail(w, err)
			return
		}
	}
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	f := msgForm{About: "new"}
	if id, ok := parseID(r.URL.Query().Get("task")); ok {
		if t, found := sn.byID[id]; found && sn.shown(t) && t.Status != store.Done {
			f.About = r.URL.Query().Get("task")
		}
	}
	p, err := s.messagePage(sn, l, f, true, 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	switch {
	case r.URL.Query().Get("sent") == "1":
		p.Notice = l.T("sent")
	case r.URL.Query().Get("saved") == "1":
		p.Notice = l.T("msg_saved")
	case r.URL.Query().Get("deleted") == "1":
		p.Notice = l.T("msg_deleted")
	case r.URL.Query().Get("locked") == "1":
		p.Errors = []string{l.T("msg_locked")}
	}
	s.render(w, r, l, http.StatusOK, "message", l.T("msg_title"), "message", p)
}

// 反馈说明的字数范围，表单、字数提示、app.js 都从 messagePage 取
const (
	minBody = 30
	maxBody = 5000
)

// readPost 读页面提交的表单。只接受本页面提交的，挡住别的网站借浏览器里记住的登录代发。
func readPost(w http.ResponseWriter, r *http.Request) bool { return readForm(w, r, 64<<10) }

// readForm 同 readPost，limit 是请求体上限。带文件的表单（multipart）也收，文件在 r.MultipartForm 里，用完调 dropForm
func readForm(w http.ResponseWriter, r *http.Request, limit int64) bool {
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			http.Error(w, "forbidden", http.StatusForbidden)
			return false
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	var err error
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		err = r.ParseMultipartForm(8 << 20)
	} else {
		err = r.ParseForm()
	}
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return false
	}
	return true
}

// dropForm 删掉 multipart 表单超出内存上限时写到临时目录的文件
func dropForm(r *http.Request) {
	if r.MultipartForm != nil {
		r.MultipartForm.RemoveAll()
	}
}

func postedMsg(r *http.Request) msgForm {
	return msgForm{
		About:   r.PostForm.Get("about"),
		Project: r.PostForm.Get("project"),
		Body:    strings.TrimSpace(r.PostForm.Get("body")),
		Due:     r.PostForm.Get("due"),
		Urgency: r.PostForm.Get("urgency"),
		Drop:    r.PostForm["drop"],
	}
}

func (s *Server) messagePost(w http.ResponseWriter, r *http.Request, l *Lang) {
	if !readForm(w, r, msgPostLimit) {
		return
	}
	defer dropForm(r)
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	f := postedMsg(r)
	m, errs := s.validate(sn, l, f, 0)
	var ups []upload
	if !sn.cfg.NoImages {
		var imgErrs []string
		ups, imgErrs = readImages(r, l, maxImages, nil)
		errs = append(errs, imgErrs...)
	}
	if len(errs) == 0 {
		if err := s.writeImages(ups); err != nil {
			s.fail(w, err)
			return
		}
		m.Images, m.IP = uploadNames(ups), remoteIP(r)
		if _, err := s.st.AddMessage(m); err != nil {
			s.fail(w, err)
			return
		}
		http.Redirect(w, r, l.Base()+"/message?sent=1", http.StatusSeeOther)
		return
	}
	p, err := s.messagePage(sn, l, f, true, 0)
	if err != nil {
		s.fail(w, err)
		return
	}
	p.Errors = errs
	s.render(w, r, l, http.StatusUnprocessableEntity, "message", l.T("msg_title"), "message", p)
}

func (s *Server) validate(sn *snapshot, l *Lang, f msgForm, linked int64) (store.Message, []string) {
	m := store.Message{Body: f.Body, WantBy: f.Due, Urgency: f.Urgency}
	var errs []string
	switch n := utf8.RuneCountInString(f.Body); {
	case n < minBody:
		errs = append(errs, l.T("err_short", "min", minBody))
	case n > maxBody:
		errs = append(errs, l.T("err_long", "max", maxBody))
	}
	if f.About == "new" {
		if f.Project != "" {
			root, ok := s.projectByName(sn, f.Project)
			if !ok {
				errs = append(errs, l.T("err_project"))
			}
			m.Project = root
		}
	} else {
		id, ok := parseID(f.About)
		t, found := sn.byID[id]
		if !ok || !found || !sn.shown(t) && id != linked {
			errs = append(errs, l.T("err_task"))
		} else {
			m.TaskID, m.Project = t.ID, t.Project
		}
	}
	if store.CheckDate(f.Due) != nil {
		errs = append(errs, l.T("err_date"))
	}
	if f.Urgency != "" && !slices.Contains(store.Urgencies, f.Urgency) {
		errs = append(errs, l.T("err_urgency"))
	}
	return m, errs
}
