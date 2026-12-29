package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func ptr[T any](v T) *T { return &v }

func TestLangsHaveSameKeys(t *testing.T) {
	langs, err := loadLangs()
	if err != nil {
		t.Fatal(err)
	}
	zh := langs["zh"]
	for _, code := range langCodes {
		l := langs[code]
		if len(l.Weekdays) != 7 || len(l.WeekdaysShort) != 7 || len(l.Months) != 12 || len(l.MonthsShort) != 12 {
			t.Errorf("%s: 星期或月份数量不对", code)
		}
		for k := range zh.Strings {
			if _, ok := l.Strings[k]; !ok {
				t.Errorf("%s 缺少 %q", code, k)
			}
		}
		for k := range l.Strings {
			if _, ok := zh.Strings[k]; !ok && !strings.HasSuffix(k, "_one") {
				t.Errorf("%s 多出 %q", code, k)
			}
		}
	}
}

func TestPickLang(t *testing.T) {
	all := langCodes
	cases := []struct {
		cookie, accept string
		on             []string
		def, want      string
	}{
		{"ja", "zh-CN", all, "en", "ja"},
		{"", "zh-CN,zh;q=0.9,en;q=0.8", all, "en", "zh"},
		{"", "en-US;q=0.5,ja;q=0.9", all, "en", "ja"},
		{"", "fr-FR", all, "en", "en"},
		{"xx", "", all, "en", "en"},
		// 设置里没提供的语言，cookie 和浏览器语言都不认
		{"ja", "ja,zh;q=0.5", []string{"zh", "en"}, "en", "zh"},
		{"", "fr-FR", []string{"zh", "ja"}, "ja", "ja"},
	}
	for _, c := range cases {
		if got := pickLang(c.cookie, c.accept, c.on, c.def); got != c.want {
			t.Errorf("pickLang(%q, %q, %v) = %q, want %q", c.cookie, c.accept, c.on, got, c.want)
		}
	}
}

func TestLangFormats(t *testing.T) {
	langs, _ := loadLangs()
	d := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	want := map[string][3]string{
		"zh": {"12 月 1 日 星期二", "11-25 周三", "第 49 周 · 11 月 30 日 – 12 月 6 日"},
		"ja": {"12月1日（火）", "11-25（水）", "第 49 週 · 11月30日 – 12月6日"},
		"en": {"Tuesday, December 1", "Wed 11-25", "Week 49 · Nov 30 – Dec 6"},
	}
	for code, w := range want {
		l := langs[code]
		got := [3]string{l.Today(d), l.DateWeekday("2026-11-25"), l.WeekRange(Monday(d))}
		if got != w {
			t.Errorf("%s: got %q, want %q", code, got, w)
		}
	}
	if got := langs["en"].T("overdue", "n", 1); got != "1 day overdue" {
		t.Errorf("单数: %q", got)
	}
	if got := langs["en"].T("overdue", "n", 3); got != "3 days overdue" {
		t.Errorf("复数: %q", got)
	}
}

func TestClassifyWeek(t *testing.T) {
	mon := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	at := func(days float64) int64 { return mon.Add(time.Duration(days * 24 * float64(time.Hour))).Unix() }
	tasks := []store.Task{{ID: 1, Status: store.Done}, {ID: 2, Status: store.Doing}, {ID: 3, Status: store.Doing, WaitNote: "等客户确认格式"},
		{ID: 4, Status: store.Done}, {ID: 5, Status: store.Planned}, {ID: 6, Status: store.Doing}, {ID: 7, Status: store.Planned}}
	logs := []store.Log{
		{TaskID: 1, At: at(-3), Status: store.Doing}, {TaskID: 1, At: at(2), Status: store.Done}, // 本周完成
		{TaskID: 2, At: at(-3), Status: store.Doing},                                               // 上周起一直在做
		{TaskID: 3, At: at(1), Status: store.Doing},                                                // 做着做着受阻
		{TaskID: 4, At: at(-10), Status: store.Done},                                               // 早就完成
		{TaskID: 5, At: at(1), Status: store.Planned},                                              // 只是计划
		{TaskID: 6, At: at(8), Status: store.Doing},                                                // 下周才开始
		{TaskID: 7, At: at(1), Status: store.Doing}, {TaskID: 7, At: at(3), Status: store.Planned}, // 做了又放回计划
	}
	ids := func(ts []store.Task) []int64 {
		var out []int64
		for _, t := range ts {
			out = append(out, t.ID)
		}
		return out
	}
	g := classifyWeek(tasks, logs, mon, mon.AddDate(0, 0, 7), true)
	if !slices.Equal(ids(g.Done), []int64{1}) || !slices.Equal(ids(g.Doing), []int64{2, 7}) || !slices.Equal(ids(g.Blocked), []int64{3}) {
		t.Fatalf("本周：现在受阻的进行中任务放进受阻组: done=%v doing=%v blocked=%v", ids(g.Done), ids(g.Doing), ids(g.Blocked))
	}
	g = classifyWeek(tasks, logs, mon, mon.AddDate(0, 0, 7), false)
	if !slices.Equal(ids(g.Doing), []int64{2, 3, 7}) || len(g.Blocked) != 0 {
		t.Fatalf("过去的周：受阻不记历史，都算在做: doing=%v blocked=%v", ids(g.Doing), ids(g.Blocked))
	}

	// 完成了按周内完成的时间排，新的在前；8 号周内完成后重开、下周又完成，按周内那次算
	tasks = []store.Task{{ID: 8, Status: store.Done}, {ID: 9, Status: store.Done}, {ID: 10, Status: store.Done}}
	logs = []store.Log{
		{TaskID: 8, At: at(1), Status: store.Done}, {TaskID: 8, At: at(1.5), Status: store.Doing}, {TaskID: 8, At: at(4), Status: store.Done},
		{TaskID: 9, At: at(3), Status: store.Done},
		{TaskID: 10, At: at(2), Status: store.Done},
	}
	if g = classifyWeek(tasks, logs, mon, mon.AddDate(0, 0, 7), false); !slices.Equal(ids(g.Done), []int64{8, 9, 10}) {
		t.Errorf("完成了按完成时间倒序: %v", ids(g.Done))
	}
	logs[2].At = at(9)
	if g = classifyWeek(tasks, logs, mon, mon.AddDate(0, 0, 7), false); !slices.Equal(ids(g.Done), []int64{9, 10}) {
		t.Errorf("周末时已重开的不算完成: %v", ids(g.Done))
	}
}

type fixture struct {
	srv *httptest.Server
	st  *store.Store
	ids map[string]int64
	dir string
	// local 为真时当作本机打开，默认当作从局域网打开
	local  bool
	server *Server
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 12, 1, 15, 0, 0, 0, time.Local)
	st.Now = func() time.Time { return now.Add(-48 * time.Hour) }
	f := &fixture{st: st, ids: map[string]int64{}, dir: dir}
	add := func(key, project string, p store.Patch) {
		id, err := st.AddTask(project, "s1", p)
		if err != nil {
			t.Fatal(err)
		}
		f.ids[key] = id
	}
	add("late", "/w/acme-site", store.Patch{Title: ptr("笔记导出 CSV 超时"), Status: ptr(store.Doing), Progress: ptr(80), Due: ptr("2026-11-27")})
	st.UpdateTask(f.ids["late"], "s1", store.Patch{Due: ptr("2026-11-28"), Log: "排序也要一起改", Commits: []string{"3f9c2ab"}})
	add("member", "/w/acme-site", store.Patch{Title: ptr("acme-site 账号接口"), Status: ptr(store.Scheduled), PlanStart: ptr("2026-12-02"), Due: ptr("2026-12-09")})
	add("blocked", "/w/acme-notes", store.Patch{Title: ptr("客户端接入新的账号接口"), Status: ptr(store.Doing), Stage: ptr(store.Verify),
		WaitTask: ptr(f.ids["member"]), Progress: ptr(40)})
	add("secret", "/w/acme-site", store.Patch{Title: ptr("不公开的事"), Private: ptr(true), Status: ptr(store.Doing)})
	add("excl", "/w/hidden", store.Patch{Title: ptr("排除项目里的事")})
	add("done", "/w/acme-blog", store.Patch{Title: ptr("修复登录页错位")})
	st.Now = func() time.Time { return now.Add(-2 * time.Hour) }
	st.UpdateTask(f.ids["done"], "s1", store.Patch{Status: ptr(store.Done)})
	st.Now = func() time.Time { return now }

	cfg := config.Config{Port: 7878, Exclude: []string{"/w/hidden"}}
	if err := cfg.Save(dir); err != nil {
		t.Fatal(err)
	}
	s, err := New(st, dir, "pw", "b1")
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	s.isLocal = func(*http.Request) bool { return f.local }
	s.commitLines = func(root, sha string) (int, error) {
		if root == "/w/acme-site" && sha == "3f9c2ab" {
			return 240, nil
		}
		return 0, errors.New("not in repo")
	}
	f.server = s
	s.Ops.EditTask = func(id int64, p store.Patch) error { return st.UpdateTask(id, "", p) }
	f.srv = httptest.NewServer(s.Handler())
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fixture) do(t *testing.T, method, path string, form url.Values, pw string) (*http.Response, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, f.srv.URL+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if pw != "" {
		req.SetBasicAuth("anyone", pw)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestAuth(t *testing.T) {
	f := setup(t)
	resp, body := f.do(t, "GET", "/ja/week", nil, "")
	if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("WWW-Authenticate") != "" ||
		!strings.Contains(body, `name="password"`) || !strings.Contains(body, `value="/ja/week"`) || !strings.Contains(body, "パスワード") {
		t.Fatalf("没登录应显示页面里的登录表单，不弹浏览器密码框: %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
	for _, p := range []string{"/favicon.svg", "/apple-touch-icon.png", "/static/app.js"} {
		if resp, _ := f.do(t, "GET", p, nil, ""); resp.StatusCode != 200 {
			t.Errorf("登录页要用的 %s 应能直接取: %d", p, resp.StatusCode)
		}
	}
	if resp, body := f.do(t, "POST", "/login", url.Values{"password": {"wrong"}, "next": {"/zh/"}}, ""); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "密码不对") {
		t.Fatalf("密码错: %d", resp.StatusCode)
	}

	resp, _ = f.do(t, "POST", "/login", url.Values{"password": {"pw"}, "next": {"/ja/week"}}, "")
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == authCookie {
			cookie = c
		}
	}
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ja/week" || cookie == nil || cookie.MaxAge != authMaxAge || !cookie.HttpOnly {
		t.Fatalf("登录后应回到原页面并记住: %d %q %+v", resp.StatusCode, resp.Header.Get("Location"), cookie)
	}
	req, _ := http.NewRequest("GET", f.srv.URL+"/ja/week", nil)
	req.AddCookie(&http.Cookie{Name: authCookie, Value: cookie.Value})
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != 200 || !strings.Contains(strings.Join(r2.Header.Values("Set-Cookie"), ";"), authCookie+"=") {
		t.Fatalf("带着记住的登录应能打开，并续期: %d %v", r2.StatusCode, r2.Header.Values("Set-Cookie"))
	}

	for _, next := range []string{"//evil.example/", "https://evil.example/", "/\\evil.example"} {
		resp, _ := f.do(t, "POST", "/login", url.Values{"password": {"pw"}, "next": {next}}, "")
		if loc := resp.Header.Get("Location"); loc != "/" {
			t.Errorf("next=%q 不应跳到别的网站: %q", next, loc)
		}
	}

	resp, body = f.do(t, "GET", "/healthz", nil, "pw")
	if resp.StatusCode != 200 || !strings.Contains(body, `"build":"b1"`) || !strings.Contains(body, `"auth":true`) {
		t.Fatalf("钩子用 Basic 头查 healthz: %d %s", resp.StatusCode, body)
	}
	if resp, _ := f.do(t, "GET", "/healthz", nil, "old"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("密码改过后钩子应拿到 401: %d", resp.StatusCode)
	}
}

func TestNoPassword(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s, err := New(st, dir, "", "b")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/zh/": "进度", "/healthz": `"auth":false`} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: status %d, 应包含 %q", path, rec.Code, want)
		}
	}
}

func TestRootRedirectAndCookie(t *testing.T) {
	f := setup(t)
	req, _ := http.NewRequest("GET", f.srv.URL+"/", nil)
	req.SetBasicAuth("x", "pw")
	req.Header.Set("Accept-Language", "ja,en;q=0.5")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if loc := resp.Header.Get("Location"); loc != "/ja/" {
		t.Fatalf("Location = %q", loc)
	}
	resp, _ = f.do(t, "GET", "/en/week", nil, "pw")
	if c := resp.Header.Get("Set-Cookie"); !strings.Contains(c, "lang=en") {
		t.Fatalf("Set-Cookie = %q", c)
	}
}

func TestPages(t *testing.T) {
	f := setup(t)
	pages := []struct {
		path string
		has  []string
		not  []string
	}{
		{"/zh/", []string{"笔记导出 CSV 超时", "超期 3 天", "改期 1 次", "12-02 开始", "在等 acme-site 账号接口", "受阻", "待验证", "修复登录页错位", "更新于 13:00",
			`id="col-doing"`, `id="col-sched"`, `id="col-plan"`},
			[]string{"不公开的事", "排除项目里的事", `id="col-wait"`, "等待中"}},
		{"/ja/", []string{"3 日超過", "acme-site 账号接口 待ち", "ブロック中", "確認待ち", "進捗", `lang="ja"`, "font-ja"}, nil},
		{"/en/by-project", []string{"acme-site", "In progress 1 · Scheduled 1", "Not set", "Done in last 30 days 1"}, []string{">hidden</h2>", "排除项目里的事"}},
		{"/zh/week", []string{"本周", "第 49 周", "笔记导出 CSV 超时", "第 49 周简报（11-30 – 12-06）", "- [acme-blog] 修复登录页错位（12-01）"}, nil},
		{"/en/week?w=2026-11-23", []string{"Weekly report", "Week 48", `href="/en/week?w=2026-11-30"`}, nil},
		{"/zh/message", []string{"新需求", "<optgroup label=\"acme-site\">", "<option>acme-blog</option>"}, []string{"不公开的事", "<option>hidden</option>"}},
	}
	for _, p := range pages {
		resp, body := f.do(t, "GET", p.path, nil, "pw")
		if resp.StatusCode != 200 {
			t.Errorf("%s: status %d", p.path, resp.StatusCode)
			continue
		}
		for _, s := range p.has {
			if !strings.Contains(body, s) {
				t.Errorf("%s: 应包含 %q", p.path, s)
			}
		}
		for _, s := range p.not {
			if strings.Contains(body, s) {
				t.Errorf("%s: 不应包含 %q", p.path, s)
			}
		}
	}
}

func TestTaskPage(t *testing.T) {
	f := setup(t)
	late := f.ids["late"]
	for _, c := range []store.Check{{TaskID: late, Kind: store.CheckReview, Result: store.CheckPass}, {TaskID: late, Kind: store.CheckE2E, Result: store.CheckFail, Note: "登录超时"}} {
		if err := f.st.SetCheck(c); err != nil {
			t.Fatal(err)
		}
	}
	resp, body := f.do(t, "GET", "/zh/task/"+itoa(late), nil, "pw")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, s := range []string{"排序也要一起改", "预计完成改为 11-28", "改过 1 次，最早定的是 11-27", "3f9c2ab", "11-28 周六", "message?task=",
		">检查</dt>", "代码审查通过 · E2E 没过（登录超时）"} {
		if !strings.Contains(body, s) {
			t.Errorf("应包含 %q", s)
		}
	}
	if strings.Contains(body, "受阻") {
		t.Error("没受阻的任务不应显示受阻说明")
	}
	if _, board := f.do(t, "GET", "/zh/", nil, "pw"); !strings.Contains(board, ">代码审查通过</span>") || !strings.Contains(board, `title="登录超时">E2E 没过</span>`) {
		t.Error("进度页卡片应显示检查标签，备注放在悬停里")
	}

	_, body = f.do(t, "GET", "/zh/task/"+itoa(f.ids["blocked"]), nil, "pw")
	for _, s := range []string{"待验证", "受阻", "在等", `href="/zh/task/` + itoa(f.ids["member"]) + `">acme-site 账号接口</a>`} {
		if !strings.Contains(body, s) {
			t.Errorf("受阻任务的详情页应包含 %q", s)
		}
	}
	if strings.Contains(body, ">检查</dt>") {
		t.Error("没跑过检查的任务不显示检查行")
	}
	// 等的任务完成后提示可以继续
	if err := f.st.UpdateTask(f.ids["member"], "", store.Patch{Status: ptr(store.Done)}); err != nil {
		t.Fatal(err)
	}
	if _, body = f.do(t, "GET", "/zh/task/"+itoa(f.ids["blocked"]), nil, "pw"); !strings.Contains(body, " 已完成，") || !strings.Contains(body, "可以继续") {
		t.Error("等的任务完成后应提示可以继续")
	}
	for _, key := range []string{"secret", "excl"} {
		if resp, _ := f.do(t, "GET", "/zh/task/"+itoa(f.ids[key]), nil, "pw"); resp.StatusCode != 404 {
			t.Errorf("%s: status %d, want 404", key, resp.StatusCode)
		}
	}
	if resp, _ := f.do(t, "GET", "/zh/task/abc", nil, "pw"); resp.StatusCode != 404 {
		t.Errorf("非数字 id: %d", resp.StatusCode)
	}
}

func TestTaskPageLinksFollowups(t *testing.T) {
	f := setup(t)
	orig, err := f.st.Task(f.ids["member"])
	if err != nil {
		t.Fatal(err)
	}
	next, _ := f.st.AddTask(orig.Project, "", store.Patch{Title: ptr("账号接口加限流"), Status: ptr(store.Doing), Follows: &orig.ID})
	f.st.AddTask(orig.Project, "", store.Patch{Title: ptr("不公开的后续"), Status: ptr(store.Doing), Follows: &orig.ID, Private: ptr(true)})

	_, body := f.do(t, "GET", "/zh/task/"+itoa(next), nil, "pw")
	if !strings.Contains(body, ">接着</dt>") || !strings.Contains(body, `href="/zh/task/`+itoa(orig.ID)+`">acme-site 账号接口</a>`) {
		t.Error("后续任务的详情页应链接到它接着做的那条")
	}
	_, body = f.do(t, "GET", "/zh/task/"+itoa(orig.ID), nil, "pw")
	if !strings.Contains(body, ">后续</dt>") || !strings.Contains(body, `href="/zh/task/`+itoa(next)+`">账号接口加限流</a>`) {
		t.Error("原来那条的详情页应列出接着它做的任务")
	}
	if strings.Contains(body, "不公开的后续") {
		t.Error("不公开的后续任务不列")
	}
	if strings.Contains(body, ">接着</dt>") {
		t.Error("没有接着别的任务做的，不显示这一行")
	}
}

func TestNavCarriesLatestMessageTimeForRedDot(t *testing.T) {
	f := setup(t)
	if _, body := f.do(t, "GET", "/zh/", nil, "pw"); !strings.Contains(body, `data-msg-at="0"`) {
		t.Fatal("没有反馈时时间应为 0，红点不亮")
	}
	if _, err := f.st.AddMessage(store.Message{Body: "x"}); err != nil {
		t.Fatal(err)
	}
	want := `data-msg-at="` + strconv.FormatInt(f.st.Now().Unix(), 10) + `"`
	if _, body := f.do(t, "GET", "/zh/week", nil, "pw"); !strings.Contains(body, want) {
		t.Fatalf("每一页的导航都应带上最后一条反馈的时间 %s", want)
	}
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); !strings.Contains(body, `data-item-at="`+strconv.FormatInt(f.st.Now().Unix(), 10)+`"`) {
		t.Fatal("反馈列表的每条都应带上新增或回复的时间，比上次打开时新的亮红点")
	}
}

func TestDoneMessagesDoNotLightRedDot(t *testing.T) {
	f := setup(t)
	now := f.server.now()
	add := func(task int64, ago time.Duration) string {
		f.st.Now = func() time.Time { return now.Add(-ago) }
		if _, err := f.st.AddMessage(store.Message{Body: "x", TaskID: task}); err != nil {
			t.Fatal(err)
		}
		return itoa(now.Add(-ago).Unix())
	}
	has := func(want string) bool {
		_, body := f.do(t, "GET", "/zh/message", nil, "pw")
		return strings.Contains(body, want)
	}
	open := add(f.ids["blocked"], 3*time.Hour)
	done := add(f.ids["late"], 2*time.Hour)
	f.st.Now = func() time.Time { return now }
	f.st.UpdateTask(f.ids["late"], "s1", store.Patch{Status: ptr(store.Done)})
	if !has(`data-msg-at="`+done+`"`) || !has(`data-item-at="`+done+`"`) {
		t.Error("还没人收到的反馈，任务完成了也要亮")
	}
	if err := f.st.AckAll(store.ReadOnPage); err != nil {
		t.Fatal(err)
	}
	if !has(`data-msg-at="`+open+`"`) || !has(`data-item-at="`+open+`"`) {
		t.Error("导航的红点只看还没办完的反馈")
	}
	if has(`data-item-at="` + done + `"`) {
		t.Error("已完成的反馈在列表里不亮红点")
	}
	if !has(`data-msg-all="` + done + `"`) {
		t.Error("记已读的时间要算上已完成的，不然任务重新打开后看过的又亮")
	}

	cancelled := add(f.ids["member"], time.Hour)
	f.st.Now = func() time.Time { return now }
	f.st.UpdateTask(f.ids["member"], "s1", store.Patch{Status: ptr(store.Cancelled), Reason: ptr("不做了")})
	if err := f.st.AckAll(store.ReadOnPage); err != nil {
		t.Fatal(err)
	}
	if !has(`data-msg-at="`+cancelled+`"`) || !has(`data-item-at="`+cancelled+`"`) {
		t.Error("任务取消了的反馈照常亮")
	}

	onDone := add(f.ids["done"], 0)
	if !has(`data-msg-at="`+onDone+`"`) || !has(`data-item-at="`+onDone+`"`) {
		t.Error("挂到早就完成的任务上的新反馈还没办，要亮")
	}
}

func TestMessageStatusFollowsLinkedTask(t *testing.T) {
	f := setup(t)
	add := func(task int64, reply bool) store.Message {
		id, err := f.st.AddMessage(store.Message{Body: "x", TaskID: task})
		if err != nil {
			t.Fatal(err)
		}
		if reply {
			f.st.Reply(id, "s1", "收到，下周做")
		}
		m, _ := f.st.Message(id)
		return m
	}
	f.st.UpdateTask(f.ids["member"], "s1", store.Patch{Status: ptr(store.Cancelled), Reason: ptr("不做了")})
	f.st.Now = func() time.Time { return f.server.now().Add(-time.Hour) }
	finishing := add(f.ids["late"], false)
	f.st.Now = func() time.Time { return f.server.now() }
	f.st.UpdateTask(f.ids["late"], "s1", store.Patch{Status: ptr(store.Done)})
	done, _ := f.st.Message(finishing.ID)
	pending := add(f.ids["blocked"], true)
	l := f.server.langs["zh"]
	sn, err := f.server.snapshot(l)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name       string
		m          store.Message
		kind, text string
	}{
		{"任务没完成时回复了也不算办完", pending, "doing", "已回复"},
		{"任务在反馈之后完成就是已完成，没回复也一样", done, "done", "已完成"},
		{"挂到早就完成的任务上，按没挂任务看", add(f.ids["done"], false), "wait", "未送达"},
		{"任务取消了", add(f.ids["member"], true), "sched", "已取消"},
		{"没挂任务的回复了就算了结", add(0, true), "done", "已回复"},
		{"没挂任务、没人确认", add(0, false), "wait", "未送达"},
	} {
		if v := sn.msgView(l, c.m); v.Kind != c.kind || v.Status != c.text {
			t.Errorf("%s: kind=%s status=%s", c.name, v.Kind, v.Status)
		}
	}
}

func TestMessageEditOffersDoneTasks(t *testing.T) {
	f := setup(t)
	f.local = true
	id, _ := f.st.AddMessage(store.Message{Body: strings.Repeat("字", 30)})
	_, body := f.do(t, "GET", "/zh/message/"+itoa(id)+"/edit", nil, "pw")
	if !strings.Contains(body, `<option value="`+itoa(f.ids["done"])+`"`) {
		t.Fatal("改反馈时要能挂到已完成的任务上")
	}
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); strings.Contains(body, `<option value="`+itoa(f.ids["done"])+`"`) {
		t.Fatal("写新反馈时仍然不列已完成的任务")
	}
}

func TestMessageListCollapsesOnlyOnMessagePage(t *testing.T) {
	f := setup(t)
	if _, err := f.st.AddMessage(store.Message{Body: "正文", TaskID: f.ids["late"]}); err != nil {
		t.Fatal(err)
	}
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); !strings.Contains(body, `<details class="group/msg" name="msgs">`) {
		t.Fatal("反馈页的列表要能收起，同一组同时只展开一条")
	}
	if _, body := f.do(t, "GET", "/zh/task/"+itoa(f.ids["late"]), nil, "pw"); strings.Contains(body, `name="msgs"`) || !strings.Contains(body, "正文") {
		t.Fatal("任务页上的反馈照常全部显示")
	}
}

func TestMessagePost(t *testing.T) {
	f := setup(t)
	long := strings.Repeat("字", 30)
	bad := []url.Values{
		{"about": {"new"}, "body": {"太短"}},
		{"about": {itoa(f.ids["secret"])}, "body": {long}},
		{"about": {"new"}, "project": {"hidden"}, "body": {long}},
		{"about": {"new"}, "body": {long}, "due": {"12/05"}},
		{"about": {"new"}, "body": {long}, "urgency": {"later"}},
	}
	for _, form := range bad {
		resp, body := f.do(t, "POST", "/zh/message", form, "pw")
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, `role="alert"`) {
			t.Errorf("%v: status %d", form, resp.StatusCode)
		}
	}
	if p, _ := f.st.Pending(); len(p) != 0 {
		t.Fatalf("不合格的留言不应存下: %+v", p)
	}

	resp, _ := f.do(t, "POST", "/ja/message", url.Values{"about": {itoa(f.ids["late"])}, "body": {long}, "urgency": {"soon"}, "due": {"2026-12-05"}}, "pw")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/ja/message?sent=1" {
		t.Fatalf("status %d, location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	f.do(t, "POST", "/zh/message", url.Values{"about": {"new"}, "project": {"acme-site"}, "body": {long}}, "pw")
	p, _ := f.st.Pending()
	if len(p) != 2 || p[0].TaskID != f.ids["late"] || p[0].Project != "/w/acme-site" || p[1].Project != "/w/acme-site" || p[1].TaskID != 0 {
		t.Fatalf("pending = %+v", p)
	}
	_, body := f.do(t, "GET", "/ja/message?sent=1", nil, "pw")
	if !strings.Contains(body, "送信しました") || !strings.Contains(body, "未配信") {
		t.Fatal("提交后应显示提示和未送达状态")
	}

	req, _ := http.NewRequest("POST", f.srv.URL+"/zh/message", strings.NewReader("about=new&body="+long))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://evil.example")
	req.SetBasicAuth("x", "pw")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusForbidden {
		t.Fatalf("别的网站来的提交: status %d", r2.StatusCode)
	}
}

func TestEmptyBoard(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s, err := New(st, dir, "pw", "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/zh/", "/zh/by-project", "/zh/week", "/zh/message"} {
		req := httptest.NewRequest("GET", path, nil)
		req.SetBasicAuth("x", "pw")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Errorf("%s: status %d: %s", path, rec.Code, rec.Body)
		}
	}
}

func TestAssets(t *testing.T) {
	f := setup(t)
	for _, p := range []string{"/favicon.svg", "/apple-touch-icon.png", "/static/app.js"} {
		if resp, _ := f.do(t, "GET", p, nil, "pw"); resp.StatusCode != 200 {
			t.Errorf("%s: status %d", p, resp.StatusCode)
		}
	}
	if _, err := os.Stat("assets/style.css"); err == nil {
		if resp, _ := f.do(t, "GET", "/static/style.css?v=b1", nil, "pw"); resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("style.css: %d %q", resp.StatusCode, resp.Header.Get("Cache-Control"))
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestDoneLoadMore(t *testing.T) {
	f := setup(t)
	_, body := f.do(t, "GET", "/zh/", nil, "pw")
	if strings.Contains(body, `aria-controls="done-list"`) || strings.Contains(body, `first:border-t-0" hidden>`) {
		t.Error("不满 doneStep 条时不藏、不显示加载更多")
	}
	var last int64
	for i := range doneStep + 2 {
		id, err := f.st.AddTask("/w/acme-blog", "", store.Patch{Title: ptr("已完成第 " + strconv.Itoa(i+2) + " 条"), Status: ptr(store.Done)})
		if err != nil {
			t.Fatal(err)
		}
		last = id
	}
	_, body = f.do(t, "GET", "/zh/", nil, "pw")
	for _, s := range []string{"<details class=\"group mt-10\" open>", "收起", "12-01 15:00", `aria-controls="done-list"`,
		`data-step="` + strconv.Itoa(doneStep) + `"`, "加载更多（还有 3 个）", `data-fresh="` + itoa(last) + `"`} {
		if !strings.Contains(body, s) {
			t.Errorf("应包含 %q", s)
		}
	}
	if n := strings.Count(body, `<li class="relative flex items-center justify-between`); n != doneStep+3 {
		t.Errorf("已完成应一次输出全部 %d 条, 实际 %d", doneStep+3, n)
	}
	if n := strings.Count(body, `first:border-t-0" hidden>`); n != 3 {
		t.Errorf("前 %d 条之外的 3 条应藏起来, 实际藏了 %d 条", doneStep, n)
	}
	for _, s := range []string{"?p=", "第 1 / 2 页"} {
		if strings.Contains(body, s) {
			t.Errorf("不再翻页，不应包含 %q", s)
		}
	}
}

func TestContentTranslation(t *testing.T) {
	f := setup(t)
	if err := (config.Config{Port: 7878, Exclude: []string{"/w/hidden"}, Translate: true}).Save(f.dir); err != nil {
		t.Fatal(err)
	}
	f.st.SaveTranslations("ja", map[string]string{
		store.TextKey("笔记导出 CSV 超时"): "ノート CSV 出力のタイムアウト",
		store.TextKey("排序也要一起改"):     "並べ替えも直す",
	})
	get := func(path string) string {
		t.Helper()
		_, body := f.do(t, "GET", path, nil, "pw")
		return body
	}
	body := get("/ja/")
	if !strings.Contains(body, "ノート CSV 出力のタイムアウト") || strings.Contains(body, "笔记导出 CSV 超时") {
		t.Error("日语页面应显示译文")
	}
	if body := get(fmt.Sprintf("/ja/task/%d", f.ids["late"])); !strings.Contains(body, "並べ替えも直す") {
		t.Error("任务页的进展应显示译文")
	}
	f.st.SaveTranslations("zh", map[string]string{store.TextKey("笔记导出 CSV 超时"): "笔记导出 CSV 超时"})
	if body := get("/zh/"); !strings.Contains(body, "笔记导出 CSV 超时") {
		t.Error("原文就是这种语言时显示原文")
	}

	if err := (config.Config{Port: 7878, Translate: false}).Save(f.dir); err != nil {
		t.Fatal(err)
	}
	if body := get("/ja/"); !strings.Contains(body, "笔记导出 CSV 超时") {
		t.Error("关了翻译应显示原文")
	}
}

func TestEnabledLangs(t *testing.T) {
	f := setup(t)
	if err := (config.Config{Port: 7878, UILangs: []string{"zh", "en"}, MainLang: "zh"}).Save(f.dir); err != nil {
		t.Fatal(err)
	}
	if resp, _ := f.do(t, "GET", "/ja/week?x=1", nil, "pw"); resp.StatusCode != 303 || resp.Header.Get("Location") != "/zh/week?x=1" {
		t.Errorf("没提供的语言应转到默认语言: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	req, _ := http.NewRequest("GET", f.srv.URL+"/", nil)
	req.Header.Set("Accept-Language", "ja,fr;q=0.5")
	req.SetBasicAuth("anyone", "pw")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Location") != "/zh/" {
		t.Errorf("浏览器语言都没提供时用默认语言: %s", resp.Header.Get("Location"))
	}
	if _, body := f.do(t, "GET", "/en/", nil, "pw"); strings.Contains(body, `hreflang="ja"`) || !strings.Contains(body, `hreflang="zh"`) {
		t.Error("语言菜单只列提供的语言")
	}
	(config.Config{Port: 7878, UILangs: []string{"en"}}).Save(f.dir)
	if _, body := f.do(t, "GET", "/en/", nil, "pw"); strings.Contains(body, `hreflang="en"`) {
		t.Error("只有一种语言时不显示语言菜单")
	}
}

func TestCancelledTaskLabel(t *testing.T) {
	f := setup(t)
	f.local = true
	if err := f.st.UpdateTask(f.ids["member"], "s1", store.Patch{Status: ptr(store.Cancelled), Reason: ptr("不做了")}); err != nil {
		t.Fatal(err)
	}
	_, body := f.do(t, "GET", fmt.Sprintf("/zh/task/%d", f.ids["member"]), nil, "pw")
	if !strings.Contains(body, "已取消") || strings.Contains(body, "未排期") {
		t.Error("本机打开已取消的任务，状态应显示「已取消」")
	}
}

func TestLangLinksDropNotices(t *testing.T) {
	f := setup(t)
	_, body := f.do(t, "GET", "/zh/message?deleted=1", nil, "pw")
	if !strings.Contains(body, `href="/ja/message"`) || strings.Contains(body, "deleted=1") {
		t.Error("切换语言的链接不应带上一次性的提示参数")
	}
}

func TestShareLink(t *testing.T) {
	f := setup(t)
	host := strings.TrimPrefix(f.srv.URL, "http://")
	_, body := f.do(t, "GET", "/zh/message?deleted=1&task=3", nil, "pw")
	if want := `value="http://` + host + `/zh/message?task=3"`; !strings.Contains(body, want) {
		t.Errorf("从局域网打开时分享地址应是地址栏里的、去掉一次性提示：缺 %s", want)
	}
	if !strings.Contains(body, "请另外把密码告诉对方") {
		t.Error("设了密码时应提醒另外告诉密码")
	}
}

func TestBoardShowsWorkload(t *testing.T) {
	f := setup(t)
	done, err := f.st.Task(f.ids["done"])
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.SetLoad(done.ID, 2, done.DoneAt); err != nil {
		t.Fatal(err)
	}
	_, board := f.do(t, "GET", "/zh/", nil, "pw")
	if !strings.Contains(board, `title="工作量 2/6：0 条进展"`) {
		t.Fatalf("定过级的任务显示工作量:\n%s", board)
	}
	if n := strings.Count(board, `role="img" aria-label="工作量`); n != 1 {
		t.Fatalf("有进展和提交但还没定级的任务不显示工作量，应只有 1 个，有 %d 个", n)
	}
	if pend, _ := f.st.PendingCommits(); len(pend) != 0 {
		t.Fatalf("打开页面时补算过的提交不再算: %+v", pend)
	}
}

func TestSafeNextRejectsOffsiteTricks(t *testing.T) {
	for next, want := range map[string]string{
		"/zh/task/3?x=1":      "/zh/task/3?x=1",
		"":                    "/",
		"https://evil.example": "/",
		"//evil.example":      "/",
		"/\\evil.example":     "/",
		"/\t/evil.example":    "/",
		"/\n/evil.example":    "/",
		"/zh/\\evil":          "/",
		"/x#/../\t/evil.example": "/",
	} {
		if got := safeNext(next); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", next, got, want)
		}
	}
}

func TestMessageInExcludedProjectHidesName(t *testing.T) {
	f := setup(t)
	if _, err := f.st.AddMessage(store.Message{Project: "/w/hidden", Body: "加个导出"}); err != nil {
		t.Fatal(err)
	}
	_, body := f.do(t, "GET", "/zh/message", nil, "pw")
	if strings.Contains(body, "新需求 · hidden") || !strings.Contains(body, "一项未公开的工作") {
		t.Fatalf("隐藏项目的反馈不显示项目名:\n%s", body)
	}
}

func TestMessageIPShownOnlyOnThisMachine(t *testing.T) {
	f := setup(t)
	f.do(t, "POST", "/zh/message", url.Values{"about": {"new"}, "body": {strings.Repeat("字", 30)}}, "pw")
	p, _ := f.st.Pending()
	if len(p) != 1 || p[0].IP != "127.0.0.1" {
		t.Fatalf("应记下提交人的 IP: %+v", p)
	}
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); strings.Contains(body, "来自 127.0.0.1") || strings.Contains(body, "visitors?ip=") {
		t.Fatal("从局域网打开的页面上不能出现提交人的 IP")
	}
	f.local = true
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); !strings.Contains(body, "来自 127.0.0.1") || !strings.Contains(body, "/zh/settings/visitors?ip=127.0.0.1") {
		t.Fatal("本机打开要显示来源，点进去是这个 IP 的访问记录")
	}
	cfg, _ := config.Load(f.dir)
	cfg.Visitors = map[string]string{"127.0.0.1": "小林"}
	cfg.Save(f.dir)
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); !strings.Contains(body, "来自 小林") {
		t.Fatal("访客页给 IP 起了名字时显示名字")
	}
}
