package web

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// snapshot 是一次请求用到的数据。
type snapshot struct {
	cfg   config.Config
	tasks []store.Task
	byID  map[int64]store.Task
	now   time.Time
	today time.Time
	act   func(root string) (activity.Project, bool)
	// 每个任务还没回复的反馈数
	unreplied map[int64]int
	checks    map[int64][]store.Check
	loads     map[int64]store.Workload
	// 每个任务挂的提交所在的仓库
	commitRoots map[int64][]string
	// tr 是页面语言的译文，键是 store.TextKey(原文)；没开翻译时为空
	tr map[string]string
}

func (s *Server) snapshot(l *Lang) (*snapshot, error) {
	cfg, err := config.Load(s.dataDir)
	if err != nil {
		return nil, err
	}
	tasks, err := s.st.Tasks("")
	if err != nil {
		return nil, err
	}
	unreplied, err := s.st.Unreplied()
	if err != nil {
		return nil, err
	}
	checks, err := s.st.Checks()
	if err != nil {
		return nil, err
	}
	if err := s.countCommitLines(tasks); err != nil {
		return nil, err
	}
	loads, err := s.st.Workloads()
	if err != nil {
		return nil, err
	}
	commitRoots, err := s.st.CommitRoots()
	if err != nil {
		return nil, err
	}
	now := s.now()
	sn := &snapshot{unreplied: unreplied, checks: checks, loads: loads, commitRoots: commitRoots, cfg: cfg, tasks: tasks, byID: map[int64]store.Task{}, now: now,
		today: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())}
	if s.Activity != nil {
		sn.act = s.Activity.Get
	}
	if on := cfg.Enabled(); cfg.Translate && len(on) > 1 && slices.Contains(on, l.Code) {
		if sn.tr, err = s.st.Translations(l.Code); err != nil {
			return nil, err
		}
	}
	for i, t := range tasks {
		tasks[i].Title, tasks[i].WaitNote, tasks[i].Todo = sn.text(t.Title), sn.text(t.WaitNote), sn.text(t.Todo)
		sn.byID[t.ID] = tasks[i]
	}
	return sn, nil
}

// text 返回原文在页面语言里的译文，还没翻好时返回原文。
func (sn *snapshot) text(s string) string {
	if t, ok := sn.tr[store.TextKey(strings.TrimSpace(s))]; ok && strings.TrimSpace(s) != "" {
		return t
	}
	return s
}

// public 是别人能看到的任务：没标不公开、项目没被排除。已取消的另外判断。
func (sn *snapshot) public(t store.Task) bool {
	return !t.Private && !sn.cfg.Excluded(t.Project)
}

func (sn *snapshot) shown(t store.Task) bool { return sn.public(t) && t.Status != store.Cancelled }

func (sn *snapshot) name(root string) string { return sn.cfg.Name(root) }

func kindOf(s store.Status) string {
	switch s {
	case store.Doing:
		return "doing"
	case store.Scheduled:
		return "sched"
	case store.Done:
		return "done"
	}
	return "plan"
}

var kindOrder = map[string]int{"doing": 0, "sched": 1, "plan": 2, "done": 3}

type card struct {
	ID      int64
	Title   string
	Project string
	Kind    string
	Meta    []string
	// Stage、Blocked 是项目后面的短标签：做到哪一步、受阻
	Stage    *tagItem
	Blocked  *tagItem
	Wait     *wait
	WaitMore string // 受阻在等什么，显示在标题下面
	Todo     string
	// Checks 只有跑过的检查，没跑的不显示
	Checks   []tagItem
	Bar      bool
	Progress int
	// Held 是代码已提交、程序在等推送和部署：不显示百分比，免得跟「待推送」一起看着像已经做完
	Held      bool
	Tone      string
	Starts    string
	Due       string
	Overdue   int
	DueFull   string
	Finished  string
	Unreplied int
	// Load 是模型给完成的任务定的 1–6 级工作量，0 表示还没定，不显示
	Load      int
	LoadTitle string
}

type tagItem struct{ Text, Kind, Title string }

type wait struct {
	Title  string
	TaskID int64
	Done   bool
	Note   string
}

func (sn *snapshot) card(l *Lang, t store.Task) card {
	c := card{ID: t.ID, Title: t.Title, Project: sn.name(t.Project), Kind: kindOf(t.Status), Progress: t.Progress, Unreplied: sn.unreplied[t.ID]}
	c.Load, c.LoadTitle = sn.load(l, t.ID)
	if t.DueChanges > 0 {
		c.Meta = append(c.Meta, l.T("rescheduled", "n", t.DueChanges))
	}
	if t.Source != "" {
		c.Meta = append(c.Meta, l.T("source", "x", t.Source))
	}
	if t.Status == store.Doing {
		if t.Stage != store.Dev {
			// 待验证、待提交、待推送是进行中任务的下一步，用进行中的蓝色；待上线在等构建，保持灰色
			kind := "plain"
			switch t.Stage {
			case store.Verify, store.Commit, store.Push:
				kind = "doing"
			case store.Failed:
				kind = "late"
			}
			c.Stage = &tagItem{Text: l.T("stage_" + string(t.Stage)), Kind: kind}
		}
		if t.WaitTask != 0 || t.WaitNote != "" {
			c.Wait = sn.wait(l, t)
			tag, kind, more := blockedTag(l, c.Wait)
			c.Blocked = &tagItem{Text: tag, Kind: kind}
			c.WaitMore = more
		}
		if t.Todo != "" {
			c.Todo = l.T("todo", "x", t.Todo)
		}
	}
	for _, ch := range sn.checks[t.ID] {
		kind := "done"
		if ch.Result == store.CheckFail {
			kind = "late"
		}
		c.Checks = append(c.Checks, tagItem{Text: l.T("check_" + ch.Kind + "_" + ch.Result), Kind: kind, Title: ch.Note})
	}
	if t.Status == store.Scheduled && t.PlanStart != "" {
		c.Starts = l.T("starts", "d", MDString(t.PlanStart))
	}
	if t.Due != "" && t.Status != store.Done {
		c.Due = MDString(t.Due)
		c.DueFull = l.T("due_full") + " " + c.Due
		c.Overdue = sn.overdueDays(t)
	}
	if t.Status == store.Done && t.DoneAt > 0 {
		c.Finished = l.T("finished", "d", MD(time.Unix(t.DoneAt, 0).In(sn.now.Location())))
	}
	if t.Status == store.Doing {
		c.Bar, c.Held = true, t.AutoDone
		switch {
		case c.Overdue > 0:
			c.Tone = "late"
		case c.Wait != nil && !c.Wait.Done:
			c.Tone = "wait"
		case t.Progress >= 100:
			c.Tone = "done"
		default:
			c.Tone = c.Kind
		}
	}
	return c
}

func trimWaiting(note string) string {
	for _, p := range []string{"在等待", "在等", "等待", "等"} {
		if rest, ok := strings.CutPrefix(note, p); ok && rest != "" && !strings.HasPrefix(rest, "级") {
			return strings.TrimSpace(rest)
		}
	}
	return note
}

func (sn *snapshot) wait(l *Lang, t store.Task) *wait {
	w := &wait{Note: trimWaiting(t.WaitNote)}
	if t.WaitTask == 0 {
		return w
	}
	target := sn.byID[t.WaitTask]
	w.Done = target.Status == store.Done
	if sn.public(target) {
		w.Title = target.Title
		if sn.shown(target) {
			w.TaskID = target.ID
		}
	} else {
		w.Title = l.T("other_work")
	}
	return w
}

// blockedTag 是受阻的短标签和标题下面的说明。等的任务已经完成时提示可以继续，后台 resolveWaits 判断完才清掉标记。
func blockedTag(l *Lang, w *wait) (tag, kind, more string) {
	switch {
	case w.Done:
		return l.T("go_on"), "done", l.T("wait_done", "x", w.Title)
	case w.Title != "":
		more = l.T("wait_on", "x", w.Title)
		if w.Note != "" {
			more += l.T("sum_sep") + w.Note
		}
		return l.T("blocked"), "wait", more
	}
	return l.T("blocked"), "wait", l.T("wait_on", "x", w.Note)
}

func (sn *snapshot) overdueDays(t store.Task) int {
	if t.Due == "" || t.Status == store.Done || t.Status == store.Cancelled {
		return 0
	}
	due, err := time.ParseInLocation(time.DateOnly, t.Due, sn.now.Location())
	if err != nil || !sn.today.After(due) {
		return 0
	}
	return int(sn.today.Sub(due).Hours()/24 + 0.5)
}

// sortTasks 先按状态分组，同组里最近改动过的在前：进展、状态、进度一变，任务就往上排
func (sn *snapshot) sortTasks(ts []store.Task) {
	slices.SortStableFunc(ts, func(a, b store.Task) int {
		if c := cmp.Compare(kindOrder[kindOf(a.Status)], kindOrder[kindOf(b.Status)]); c != 0 {
			return c
		}
		return cmp.Or(cmp.Compare(b.UpdatedAt, a.UpdatedAt), cmp.Compare(b.ID, a.ID))
	})
}

// openTasks 是公开、没完成的任务，按进度页的顺序排
func (sn *snapshot) openTasks() []store.Task {
	var out []store.Task
	for _, t := range sn.tasks {
		if sn.shown(t) && t.Status != store.Done {
			out = append(out, t)
		}
	}
	sn.sortTasks(out)
	return out
}

// doneRecent 是进度页「已完成」里显示的任务
func (sn *snapshot) doneRecent() []store.Task {
	since := store.DoneSince(sn.now)
	var out []store.Task
	for _, t := range sn.tasks {
		if sn.shown(t) && t.Status == store.Done && t.DoneAt >= since {
			out = append(out, t)
		}
	}
	slices.SortStableFunc(out, func(a, b store.Task) int { return cmp.Compare(b.DoneAt, a.DoneAt) })
	return out
}

// 进度页每列先显示 cardStep 张，其余由「加载更多」每次多显示 cardStep 张
const cardStep = 6

type column struct {
	Kind  string
	Name  string
	Cards []card
	Step  int
}

// More 是一开始藏起来的卡片数
func (c column) More() int { return max(len(c.Cards)-c.Step, 0) }

// 已完成先显示 doneStep 条，「加载更多」每次多显示 doneStep 条
const doneStep = 10

type doneRow struct {
	ID        int64
	Title, At string
	Today     bool // 今天完成的，页面在标题左边亮蓝点
	Load      int
	LoadTitle string
}

type boardPage struct {
	Today     string
	Cols      []column
	Done      []doneRow
	DoneTotal int
	DoneStep  int
	DoneDays  int
	Empty     bool
}

// DoneMore 是一开始藏起来的已完成条数
func (p boardPage) DoneMore() int { return max(len(p.Done)-p.DoneStep, 0) }

func (sn *snapshot) board(l *Lang) boardPage {
	p := boardPage{Today: l.Today(sn.now), DoneStep: doneStep, DoneDays: store.DoneDays}
	cols := map[string]*column{}
	for _, k := range []string{"doing", "sched", "plan"} {
		p.Cols = append(p.Cols, column{Kind: k, Name: l.T(k), Step: cardStep})
	}
	for i := range p.Cols {
		cols[p.Cols[i].Kind] = &p.Cols[i]
	}
	open := sn.openTasks()
	for _, t := range open {
		c := sn.card(l, t)
		cols[c.Kind].Cards = append(cols[c.Kind].Cards, c)
	}
	done := sn.doneRecent()
	p.DoneTotal = len(done)
	for _, t := range done {
		r := doneRow{ID: t.ID, Title: t.Title, Today: t.DoneAt >= sn.today.Unix(), At: sn.clock(time.Unix(t.DoneAt, 0))}
		r.Load, r.LoadTitle = sn.load(l, t.ID)
		p.Done = append(p.Done, r)
	}
	p.Empty = len(open) == 0 && len(done) == 0
	return p
}

type projSection struct {
	Name    string
	Summary string
	Stats   []stat
	Rows    []card
}

type projectsPage struct {
	Today    string
	Sections []projSection
	Empty    bool
}

// projectTasks 按项目分出未完成的公开任务和最近 30 天完成的件数，roots 是按项目页列出的项目，按名字排好
func (sn *snapshot) projectTasks() (open map[string][]store.Task, done map[string]int, roots []string) {
	open, done = map[string][]store.Task{}, map[string]int{}
	for _, t := range sn.tasks {
		if !sn.shown(t) {
			continue
		}
		if t.Status != store.Done {
			open[t.Project] = append(open[t.Project], t)
		}
	}
	for _, t := range sn.doneRecent() {
		done[t.Project]++
	}
	for r := range open {
		roots = append(roots, r)
	}
	for r := range done {
		if _, ok := open[r]; !ok {
			roots = append(roots, r)
		}
	}
	slices.SortFunc(roots, func(a, b string) int { return cmp.Compare(sn.name(a), sn.name(b)) })
	return open, done, roots
}

func (sn *snapshot) activityRoots() []string {
	var roots []string
	for _, t := range sn.tasks {
		if !sn.public(t) {
			continue
		}
		for _, r := range append([]string{t.Project}, sn.commitRoots[t.ID]...) {
			if !slices.Contains(roots, r) && !sn.cfg.Excluded(r) {
				roots = append(roots, r)
			}
		}
	}
	return roots
}

func (sn *snapshot) byProject(l *Lang) projectsPage {
	p := projectsPage{Today: l.Today(sn.now)}
	open, done, roots := sn.projectTasks()
	for _, r := range roots {
		ts := open[r]
		sn.sortTasks(ts)
		count := map[string]int{}
		sec := projSection{Name: sn.name(r), Stats: sn.activityStats(l, r)}
		for _, t := range ts {
			c := sn.card(l, t)
			count[c.Kind]++
			sec.Rows = append(sec.Rows, c)
		}
		var parts []string
		for _, k := range []string{"doing", "sched", "plan"} {
			if count[k] > 0 {
				parts = append(parts, l.T("sum_"+k, "n", count[k]))
			}
		}
		if done[r] > 0 {
			parts = append(parts, l.T("sum_done", "n", done[r], "d", store.DoneDays))
		}
		sec.Summary = strings.Join(parts, l.T("sum_sep"))
		p.Sections = append(p.Sections, sec)
	}
	p.Empty = len(p.Sections) == 0
	return p
}

type kv struct{ K, V string }

type logLine struct {
	At     string
	Kind   string // 这条记录把状态改成了什么，没改状态时为空
	Status string
	Due    string
	Text   string
}

type taskPage struct {
	C        card
	Status   string
	Tone     string
	Logs     []logLine
	Msgs     []msgView
	Info     []kv
	DueLabel string
	Due      string
	DueLate  bool
	Changed  string
	Commits  []string
	// Follows 是这条接着做的任务，Followups 是接着这条做的任务；不公开、已取消的不列
	Follows   *taskLink
	Followups []taskLink
	// 本机打开时显示编辑、合并、删除按钮
	Local  bool
	Saved  bool
	Merged bool
	// Merge 是能把这条并进去的任务
	Merge []opt
}

type taskLink struct {
	ID    int64
	Title string
}

// mergeTargets 列出能把 t 并进去的任务：同一项目、没取消的，最近有变化的在前
func (sn *snapshot) mergeTargets(l *Lang, t store.Task) []opt {
	var ts []store.Task
	for _, o := range sn.tasks {
		if o.ID != t.ID && o.Project == t.Project && o.Status != store.Cancelled {
			ts = append(ts, o)
		}
	}
	slices.SortStableFunc(ts, func(a, b store.Task) int { return cmp.Compare(b.UpdatedAt, a.UpdatedAt) })
	out := make([]opt, len(ts))
	for i, o := range ts {
		out[i] = opt{Value: strconv.FormatInt(o.ID, 10), Label: "#" + strconv.FormatInt(o.ID, 10) + " " + o.Title + l.T("sum_sep") + statusLabel(l, o.Status)}
		if o.Private {
			out[i].Label += l.T("sum_sep") + l.T("edit_f_private")
		}
	}
	return out
}

func (s *Server) taskPage(sn *snapshot, l *Lang, t store.Task) (taskPage, error) {
	p := taskPage{C: sn.card(l, t), Status: statusLabel(l, t.Status)}
	// 卡片上只有进行中的才有进度条；详情页总是显示，其余状态按完成与否取颜色
	switch {
	case p.C.Tone != "":
		p.Tone = p.C.Tone
	case t.Status == store.Done || t.Progress >= 100:
		p.Tone = "done"
	default:
		p.Tone = "doing"
	}
	logs, err := s.st.Logs(t.ID)
	if err != nil {
		return p, err
	}
	for _, lg := range logs {
		line := logLine{Text: sn.text(lg.Text)}
		if lg.Status != "" && lg.Status != store.Cancelled {
			line.Kind = kindOf(lg.Status)
			line.Status = l.T(line.Kind)
		}
		if lg.Due != "" {
			line.Due = l.T("log_due", "d", MDString(lg.Due))
		}
		if line.Kind == "" && line.Due == "" && line.Text == "" {
			continue
		}
		line.At = sn.clock(time.Unix(lg.At, 0))
		p.Logs = append(p.Logs, line)
	}
	msgs, err := s.st.TaskMessages(t.ID)
	if err != nil {
		return p, err
	}
	for _, m := range msgs {
		p.Msgs = append(p.Msgs, sn.msgView(l, m))
	}
	dash := func(v string) string {
		if v == "" {
			return "—"
		}
		return v
	}
	started := ""
	if t.StartedAt > 0 {
		started = l.DateWeekday(time.Unix(t.StartedAt, 0).In(sn.now.Location()).Format(time.DateOnly))
	}
	p.Info = []kv{
		{l.T("f_project"), sn.name(t.Project)},
		{l.T("f_source"), dash(t.Source)},
		{l.T("f_started"), dash(started)},
	}
	if len(p.C.Checks) > 0 {
		var parts []string
		for _, ch := range p.C.Checks {
			v := ch.Text
			if ch.Title != "" {
				v += l.T("act_paren", "x", ch.Title)
			}
			parts = append(parts, v)
		}
		p.Info = append(p.Info, kv{l.T("f_checks"), strings.Join(parts, l.T("sum_sep"))})
	}
	// 做完的看实际完成时间，没做完的看预计完成
	switch {
	case t.Status == store.Done:
		p.DueLabel, p.Due = l.T("f_done"), "—"
		if t.DoneAt > 0 {
			at := time.Unix(t.DoneAt, 0).In(sn.now.Location())
			p.Due = l.DateWeekday(at.Format(time.DateOnly)) + " " + at.Format("15:04")
		}
	default:
		p.DueLabel, p.Due = l.T("f_due"), l.T("not_set")
		if t.Due != "" {
			p.Due = l.DateWeekday(t.Due)
		}
		p.DueLate = sn.overdueDays(t) > 0
		if t.DueChanges > 0 {
			p.Changed = l.T("changed", "n", t.DueChanges, "d", MDString(t.DueFirst))
		}
	}
	if f, ok := sn.byID[t.Follows]; ok && sn.shown(f) {
		p.Follows = &taskLink{f.ID, f.Title}
	}
	for _, o := range sn.tasks {
		if o.Follows == t.ID && sn.shown(o) {
			p.Followups = append(p.Followups, taskLink{o.ID, o.Title})
		}
	}
	p.Commits, err = s.st.Commits(t.ID)
	return p, err
}

type msgView struct {
	ID int64
	// Unsent 为真时从局域网打开的人也能改、删：还没有会话收到
	Unsent  bool
	About   string
	TaskID  int64
	Project string
	Kind    string
	Status  string
	Meta    []string
	Body    string
	Reply   string
	ReplyAt string
	Images  []string
	// Cleared 是已经清理掉的图片张数
	Cleared int
	// From 是提交人 IP 在访客页起的名字，没起名就是 IP；模板只在本机打开时显示
	IP, From string
	At       int64
}

func (sn *snapshot) msgView(l *Lang, m store.Message) msgView {
	v := msgView{ID: m.ID, Unsent: m.DeliveredAt == 0, Body: sn.text(m.Body), Reply: sn.text(m.Reply), At: max(m.CreatedAt, m.RepliedAt)}
	v.Images = liveImages(m.Images)
	v.Cleared = len(m.Images) - len(v.Images)
	v.IP, v.From = m.IP, m.IP
	if n := sn.cfg.Visitors[m.IP]; n != "" {
		v.From = n
	}
	switch {
	case m.TaskID != 0:
		t, ok := sn.byID[m.TaskID]
		if ok && sn.public(t) {
			v.About, v.Project = t.Title, sn.name(t.Project)
			if sn.shown(t) {
				v.TaskID = t.ID
			}
		} else {
			v.About = l.T("other_work")
		}
	case m.Project != "" && !sn.cfg.Excluded(m.Project):
		v.About = l.T("new_in", "x", sn.name(m.Project))
	case m.Project != "":
		v.About = l.T("other_work")
	default:
		v.About = l.T("new_unsure")
	}
	if m.RepliedAt > 0 {
		v.ReplyAt = sn.clock(time.Unix(m.RepliedAt, 0))
	}
	// 挂了任务的反馈办没办完看任务：回复「收到，下周做」不算办完。
	// 反馈提出之前就完成的任务（比如挂到做完的事上报问题）说明不了这条办没办，按没挂任务看
	t, linked := sn.byID[m.TaskID]
	if linked && t.Status == store.Done && t.DoneAt < m.CreatedAt {
		linked = false
	}
	switch {
	case linked && t.Status == store.Done:
		v.Kind, v.Status = "done", l.T("done")
		if m.DeliveredAt > 0 {
			v.At = 0
		}
	case linked && t.Status == store.Cancelled:
		v.Kind, v.Status = "sched", l.T("st_cancelled")
	case m.RepliedAt > 0 && linked:
		v.Kind, v.Status = "doing", l.T("st_replied")
	case m.RepliedAt > 0:
		v.Kind, v.Status = "done", l.T("st_replied")
	case m.DeliveredAt > 0:
		v.Kind, v.Status = "sched", l.T("st_delivered")
	default:
		v.Kind, v.Status = "wait", l.T("st_undelivered")
	}
	v.Meta = append(v.Meta, sn.clock(time.Unix(m.CreatedAt, 0)))
	if m.Urgency != "" {
		v.Meta = append(v.Meta, l.Urgency(m.Urgency))
	}
	if m.WantBy != "" {
		v.Meta = append(v.Meta, l.T("by_date", "d", MDString(m.WantBy)))
	}
	return v
}

type option struct {
	ID    int64
	Title string
}

type optGroup struct {
	Name string
	Opts []option
}

type msgForm struct {
	About   string
	Project string
	Body    string
	Due     string
	Urgency string
	// Drop 是改反馈时勾了删除的图片
	Drop []string
}

type editImg struct {
	File string
	Drop bool
}

type urgOpt struct {
	Value, Label string
	Checked      bool
}

type messagePage struct {
	// EditID 不为 0 时是修改这条留言
	EditID    int64
	Notice    string
	Groups    []optGroup
	Projects  []string
	Form      msgForm
	Urgencies []urgOpt
	Errors    []string
	Msgs      []msgView
	MinBody   int
	MaxBody   int
	// Images 是改反馈时已经贴着的图片；NoImages 为真时表单不显示图片
	Images        []editImg
	NoImages      bool
	MaxImages     int
	MaxImageMB    int
	MaxImageBytes int
}

// messagePage 生成反馈页的数据；list 为假时不列之前的反馈（改反馈时用不上）
func (s *Server) messagePage(sn *snapshot, l *Lang, f msgForm, list bool, linked int64) (messagePage, error) {
	p := messagePage{Form: f, MinBody: minBody, MaxBody: maxBody, NoImages: sn.cfg.NoImages, MaxImages: maxImages,
		MaxImageMB: maxImageBytes >> 20, MaxImageBytes: maxImageBytes}
	open := sn.openTasks()
	p.Groups = groupByProject(open, sn)
	slices.SortFunc(p.Groups, func(a, b optGroup) int { return cmp.Compare(a.Name, b.Name) })
	projects, err := s.publicProjects(sn)
	if err != nil {
		return p, err
	}
	p.Projects = projects
	for _, u := range append([]string{""}, store.Urgencies...) {
		label := l.T("urg_none")
		if u != "" {
			label = l.Urgency(u)
		}
		p.Urgencies = append(p.Urgencies, urgOpt{Value: u, Label: label, Checked: u == f.Urgency})
	}
	if !list {
		// 改反馈时也能挂到已完成的任务上：后台建的任务可能做完了才发现反馈没挂上
		var g optGroup
		for _, t := range sn.doneRecent() {
			g.Opts = append(g.Opts, option{ID: t.ID, Title: t.Title})
		}
		// 已经挂着的任务完成得早、不在 doneRecent 里时也要列出，不然一保存就被改成别的
		if id, ok := parseID(f.About); ok && !slices.ContainsFunc(g.Opts, func(o option) bool { return o.ID == id }) {
			if t, found := sn.byID[id]; found && sn.shown(t) && t.Status == store.Done {
				g.Opts = append(g.Opts, option{ID: t.ID, Title: t.Title})
			}
		}
		if len(g.Opts) > 0 {
			g.Name = l.T("done")
			p.Groups = append(p.Groups, g)
		}
		// 挂的任务后来不公开、取消了也要留在选项里，不然一保存就断开了
		if t, found := sn.byID[linked]; found && !sn.shown(t) {
			name := l.T("other_work")
			if sn.public(t) {
				name = t.Title
			}
			p.Groups = append(p.Groups, optGroup{Name: statusLabel(l, t.Status), Opts: []option{{ID: linked, Title: name}}})
		}
		return p, nil
	}
	msgs, err := s.st.Messages(50)
	if err != nil {
		return p, err
	}
	for _, m := range msgs {
		p.Msgs = append(p.Msgs, sn.msgView(l, m))
	}
	return p, nil
}

func groupByProject(open []store.Task, sn *snapshot) []optGroup {
	var out []optGroup
	idx := map[string]int{}
	for _, t := range open {
		name := sn.name(t.Project)
		i, ok := idx[name]
		if !ok {
			out = append(out, optGroup{Name: name})
			i = len(out) - 1
			idx[name] = i
		}
		out[i].Opts = append(out[i].Opts, option{ID: t.ID, Title: t.Title})
	}
	return out
}

// publicProjects 是新需求可以选的项目：出现过、没被排除的，按显示名排序。
func (s *Server) publicProjects(sn *snapshot) ([]string, error) {
	roots, err := s.st.Projects()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range roots {
		n := sn.name(r)
		if sn.cfg.Excluded(r) || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	slices.Sort(out)
	return out, nil
}

func (s *Server) projectByName(sn *snapshot, name string) (string, bool) {
	roots, err := s.st.Projects()
	if err != nil {
		return "", false
	}
	for _, r := range roots {
		if !sn.cfg.Excluded(r) && sn.name(r) == name {
			return r, true
		}
	}
	return "", false
}

func parseID(s string) (int64, bool) {
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}
