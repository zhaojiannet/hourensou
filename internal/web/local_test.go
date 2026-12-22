package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// post 带上本页面的 Origin 提交表单，不跟随跳转
func (f *fixture) post(t *testing.T, path string, form url.Values, origin string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", f.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth("anyone", "pw")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

func TestLocalRequest(t *testing.T) {
	cases := []struct {
		remote, host string
		want         bool
	}{
		{"127.0.0.1:5000", "localhost:7878", true},
		{"127.0.0.1:5000", "127.0.0.1:7878", true},
		{"[::1]:5000", "[::1]:7878", true},
		// 别的域名解析到本机地址时，Host 是那个域名
		{"127.0.0.1:5000", "evil.example:7878", false},
		{"192.0.2.10:5000", "localhost:7878", false},
		{"bad", "localhost", false},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr, r.Host = c.remote, c.host
		if got := localRequest(r); got != c.want {
			t.Errorf("%s %s: %v, want %v", c.remote, c.host, got, c.want)
		}
	}
}

func TestSettingsOnlyLocal(t *testing.T) {
	f := setup(t)
	if resp, _ := f.do(t, "GET", "/zh/settings", nil, "pw"); resp.StatusCode != 404 {
		t.Errorf("从局域网打开设置页: %d", resp.StatusCode)
	}
	if _, body := f.do(t, "GET", "/zh/", nil, "pw"); strings.Contains(body, "/zh/settings") {
		t.Error("从局域网打开的页面不应有设置入口")
	}
	if _, body := f.do(t, "GET", "/zh/task/"+itoa(f.ids["late"]), nil, "pw"); strings.Contains(body, "/edit") {
		t.Error("从局域网打开的任务页不应有修改表单")
	}
	if resp := f.post(t, "/zh/task/"+itoa(f.ids["late"])+"/delete", url.Values{}, f.srv.URL); resp.StatusCode != 404 {
		t.Errorf("从局域网删除任务: %d", resp.StatusCode)
	}
	if resp, _ := f.do(t, "GET", "/zh/task/"+itoa(f.ids["late"])+"/edit", nil, "pw"); resp.StatusCode != 404 {
		t.Errorf("从局域网打开编辑页: %d", resp.StatusCode)
	}

	f.local = true
	resp, body := f.do(t, "GET", "/zh/settings", nil, "pw")
	if resp.StatusCode != 200 {
		t.Fatalf("本机打开设置页: %d", resp.StatusCode)
	}
	for _, s := range []string{"/w/hidden", "不公开的事", "<details", "开启自动整理", "GitHub", "popovertarget=\"help-cf\"", "页面端口"} {
		if !strings.Contains(body, s) {
			t.Errorf("设置页应包含 %q", s)
		}
	}
	if _, body := f.do(t, "GET", "/zh/", nil, "pw"); !strings.Contains(body, "/zh/settings") {
		t.Error("本机的页面应有设置入口")
	}
	if _, body := f.do(t, "GET", "/zh/task/"+itoa(f.ids["late"]), nil, "pw"); !strings.Contains(body, "/task/"+itoa(f.ids["late"])+"/edit") || !strings.Contains(body, "/delete") {
		t.Error("本机的任务页应有编辑、删除按钮")
	}
	if resp, body := f.do(t, "GET", "/zh/task/"+itoa(f.ids["late"])+"/edit", nil, "pw"); resp.StatusCode != 200 || !strings.Contains(body, "笔记导出 CSV 超时") {
		t.Errorf("本机打开编辑页: %d", resp.StatusCode)
	}
	if resp, _ := f.do(t, "GET", "/zh/task/"+itoa(f.ids["secret"]), nil, "pw"); resp.StatusCode != 200 {
		t.Errorf("本机打开不公开的任务: %d", resp.StatusCode)
	}
	// 别的网站代发的提交
	for _, origin := range []string{"", "http://evil.example"} {
		if resp := f.post(t, "/zh/settings/access", url.Values{"port": {"9000"}}, origin); resp.StatusCode != 403 {
			t.Errorf("Origin %q: %d", origin, resp.StatusCode)
		}
	}
}

func TestSettingsSave(t *testing.T) {
	f := setup(t)
	f.local = true
	resp := f.post(t, "/zh/settings/summarize", url.Values{"model": {"haiku"}, "idle": {"5"}, "review_hour": {"0"}}, f.srv.URL)
	if resp.StatusCode != 303 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cfg, _ := config.Load(f.dir)
	if !cfg.SummarizeOff || cfg.SummarizeModel() != "haiku" || cfg.Idle() != 5 || cfg.Review() != 0 {
		t.Errorf("整理设置: %+v", cfg)
	}
	if resp := f.post(t, "/zh/settings/summarize", url.Values{"model": {"gpt"}, "idle": {"5"}, "review_hour": {"8"}, "on": {"on"}}, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "err=") {
		t.Error("不认识的模型应报错")
	}

	if resp := f.post(t, "/zh/settings/langs", url.Values{"langs": {"ja", "en"}, "default": {"ja"}, "translate": {"on"}, "tr_model": {"sonnet"}}, f.srv.URL); resp.StatusCode != 303 || !strings.HasPrefix(resp.Header.Get("Location"), "/ja/settings?") {
		t.Errorf("取消了正在用的语言应回到默认语言的设置页: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	cfg, _ = config.Load(f.dir)
	if !slices.Equal(cfg.Enabled(), []string{"ja", "en"}) || cfg.Default() != "ja" || !cfg.Translate || cfg.TranslateWith() != "sonnet" {
		t.Errorf("语言设置: %+v", cfg)
	}
	for _, bad := range []url.Values{
		{"default": {"ja"}, "tr_model": {"haiku"}},
		{"langs": {"en"}, "default": {"ja"}, "tr_model": {"haiku"}},
		{"langs": {"en"}, "default": {"en"}, "tr_model": {"gpt"}},
	} {
		if resp := f.post(t, "/ja/settings/langs", bad, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "err=") {
			t.Errorf("应报错: %v", bad)
		}
	}
	if _, body := f.do(t, "GET", "/ja/settings", nil, "pw"); !strings.Contains(body, `name="tr_model"`) || !strings.Contains(body, "Haiku（おすすめ") {
		t.Error("设置页应有翻译模型选项并标出推荐")
	}
	cfg.UILangs, cfg.MainLang = nil, ""
	cfg.Save(f.dir)

	form := url.Values{"root": {"/w/acme-site", "/w/hidden"}, "name:/w/acme-site": {"核心"}, "include:/w/hidden": {"on"}}
	if resp := f.post(t, "/zh/settings/projects", form, f.srv.URL); resp.StatusCode != 303 || !strings.HasSuffix(resp.Header.Get("Location"), "at=projects&ok=projects#projects") {
		t.Fatalf("保存项目: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp := f.post(t, "/zh/settings/access", url.Values{"port": {"7979"}, "password": {"on"}}, f.srv.URL); resp.StatusCode != 303 {
		t.Fatalf("保存网页访问: %d", resp.StatusCode)
	}
	cfg, _ = config.Load(f.dir)
	if cfg.Port != 7979 || cfg.NoPassword || cfg.Name("/w/acme-site") != "核心" || !cfg.Excluded("/w/acme-site") || cfg.Excluded("/w/hidden") {
		t.Errorf("项目和网页访问: %+v", cfg)
	}

	// 各表单只改自己那几项
	if !cfg.SummarizeOff || cfg.SummarizeModel() != "haiku" {
		t.Errorf("保存项目、网页访问冲掉了整理设置: %+v", cfg)
	}
	if resp := f.post(t, "/zh/settings/access", url.Values{"port": {"0"}}, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "err=") {
		t.Error("端口不对应报错")
	}
	if cfg, _ := config.Load(f.dir); cfg.Name("/w/acme-site") != "核心" {
		t.Error("端口出错不该动项目设置")
	}

	// 只能删隐藏的项目，删完设置页不再列出，这个目录也永远不再记录
	if _, err := f.st.AddTask("/w/acme-site", "", store.Patch{Title: ptr("要删的")}); err != nil {
		t.Fatal(err)
	}
	if resp := f.post(t, "/zh/settings/project/delete", url.Values{"root": {"/w/hidden"}}, f.srv.URL); resp.StatusCode != 400 {
		t.Errorf("显示的项目不能删: %d", resp.StatusCode)
	}
	if resp := f.post(t, "/zh/settings/project/delete", url.Values{"root": {"/w/acme-site"}}, f.srv.URL); resp.StatusCode != 303 || !strings.Contains(resp.Header.Get("Location"), "ok=project_deleted") {
		t.Fatalf("删除项目: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if ps, _ := f.st.Projects(); slices.Contains(ps, "/w/acme-site") {
		t.Errorf("项目的记录应删掉: %v", ps)
	}
	cfg, _ = config.Load(f.dir)
	if slices.Contains(cfg.Exclude, "/w/acme-site") || !cfg.Excluded("/w/acme-site") || cfg.Name("/w/acme-site") != "acme-site" || cfg.Port != 7979 {
		t.Errorf("删完移出隐藏名单和显示名、仍不记录，别的设置不动: %+v", cfg)
	}
	if _, body := f.do(t, "GET", "/zh/settings", nil, "pw"); strings.Contains(body, "/w/acme-site") {
		t.Error("删除过的项目不该再列在设置页")
	}
	// 保存项目设置时表单里没有删除过的项目，不能把它放回来记录
	if resp := f.post(t, "/zh/settings/projects", url.Values{"root": {"/w/hidden"}, "include:/w/hidden": {"on"}}, f.srv.URL); resp.StatusCode != 303 {
		t.Fatalf("保存项目: %d", resp.StatusCode)
	}
	if cfg, _ := config.Load(f.dir); !cfg.Excluded("/w/acme-site") {
		t.Error("保存项目设置后删除过的项目又开始记录了")
	}
}

func TestEditTask(t *testing.T) {
	f := setup(t)
	f.local = true
	id := f.ids["late"]
	// 当作自动整理建的任务，手工改了要记下纠正
	if err := f.st.UpdateTask(id, "", store.Patch{By: store.ByAuto, Log: "自动"}); err != nil {
		t.Fatal(err)
	}
	path := "/zh/task/" + itoa(id) + "/edit"
	if _, body := f.do(t, "GET", path, nil, "pw"); !strings.Contains(body, `name="stage"`) || !strings.Contains(body, `<option value="commit"`) || strings.Contains(body, `<option value="push"`) {
		t.Error("编辑页应有阶段下拉，只列能手工选的阶段")
	}
	for _, status := range []string{"waiting", "bogus"} {
		form := url.Values{"title": {"笔记导出 CSV 超时"}, "status": {status}, "progress": {"80"}, "due": {"2026-11-28"}}
		if resp := f.post(t, path, form, f.srv.URL); resp.StatusCode != 400 {
			t.Errorf("不认识的状态 %q 应报错: %d", status, resp.StatusCode)
		}
	}
	form := url.Values{"title": {"笔记导出 CSV 超时"}, "status": {"doing"}, "stage": {"push"}, "progress": {"80"}, "due": {"2026-11-28"}, "wait": {""}}
	if resp := f.post(t, path, form, f.srv.URL); resp.StatusCode != 400 {
		t.Errorf("待推送只由程序设，手工选应报错: %d", resp.StatusCode)
	}
	form.Set("stage", "commit")
	form.Set("wait", "等客户确认格式")
	form.Set("note", "其实在等客户")
	form.Set("todo", "转告客户改期")
	if resp := f.post(t, path, form, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "saved=1") {
		t.Fatalf("保存失败: %s", resp.Header.Get("Location"))
	}
	task, _ := f.st.Task(id)
	if task.Status != store.Doing || task.Stage != store.Commit || task.WaitNote != "等客户确认格式" || task.UpdatedBy != store.ByManual {
		t.Errorf("任务: %+v", task)
	}
	if _, body := f.do(t, "GET", "/zh/", nil, "pw"); task.Todo != "转告客户改期" || !strings.Contains(body, "待办：转告客户改期") {
		t.Errorf("待办应存下并显示在卡片上: %q", task.Todo)
	}
	cs, _ := f.st.Corrections(10)
	if len(cs) != 1 || cs[0].Note != "其实在等客户" || !strings.Contains(cs[0].After, "·commit") || !strings.Contains(cs[0].After, "受阻：等客户确认格式") {
		t.Fatalf("纠正记录: %+v", cs)
	}
	if _, body := f.do(t, "GET", "/zh/settings", nil, "pw"); !strings.Contains(body, `<details class="group/corr`) || strings.Contains(body, `group/corr `+cls("panel")+`" open`) {
		t.Error("纠正记录平时收起")
	}
	resp := f.post(t, "/zh/settings/correction/"+itoa(cs[0].ID)+"/delete", url.Values{}, f.srv.URL)
	if resp.StatusCode != 303 {
		t.Errorf("删除纠正: %d", resp.StatusCode)
	}
	if _, body := f.do(t, "GET", resp.Header.Get("Location"), nil, "pw"); !strings.Contains(body, `group/corr `+cls("panel")+`" open`) {
		t.Error("刚删完一条时纠正记录保持展开，方便接着删")
	}
	if cs, _ := f.st.Corrections(10); len(cs) != 0 {
		t.Errorf("纠正没删掉: %+v", cs)
	}

	form = url.Values{"title": {"笔记导出 CSV 超时"}, "status": {"doing"}, "stage": {"dev"}, "progress": {"80"}, "due": {"2026-11-28"}, "wait": {""}}
	if resp := f.post(t, path, form, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "saved=1") {
		t.Fatalf("进行中不写受阻也能保存: %s", resp.Header.Get("Location"))
	}
	if task, _ := f.st.Task(id); task.Stage != store.Dev || task.WaitNote != "" {
		t.Errorf("清掉受阻、阶段改回开发中: %+v", task)
	}
	form = url.Values{"title": {"笔记导出 CSV 超时"}, "status": {"planned"}, "stage": {"commit"}, "progress": {"80"}, "due": {"2026-11-28"}, "wait": {"等客户"}}
	if resp := f.post(t, path, form, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "saved=1") {
		t.Fatalf("改成未排期: %s", resp.Header.Get("Location"))
	}
	if task, _ := f.st.Task(id); task.Status != store.Planned || task.Stage != store.Dev || task.WaitNote != "" {
		t.Errorf("不是进行中时，表单里藏着的阶段和受阻不生效: %+v", task)
	}
}

func TestDeleteTask(t *testing.T) {
	f := setup(t)
	f.local = true
	member, blocked := f.ids["member"], f.ids["blocked"]
	if _, err := f.st.AddMessage(store.Message{TaskID: member, Project: "/w/acme-site", Body: "加油"}); err != nil {
		t.Fatal(err)
	}
	if resp := f.post(t, "/zh/task/"+itoa(member)+"/delete", url.Values{}, f.srv.URL); resp.StatusCode != 303 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if _, err := f.st.Task(member); err == nil {
		t.Error("任务没删掉")
	}
	if w, _ := f.st.Task(blocked); w.WaitTask != 0 || w.Status != store.Doing || w.Stage != store.Verify {
		t.Errorf("等它的任务应不再受阻，状态和阶段不变: %+v", w)
	}
	ms, _ := f.st.Messages(10)
	if len(ms) != 1 || ms[0].TaskID != 0 || ms[0].Project != "/w/acme-site" {
		t.Errorf("留言: %+v", ms)
	}
}

func TestMergeTask(t *testing.T) {
	f := setup(t)
	late, member, blocked := f.ids["late"], f.ids["member"], f.ids["blocked"]
	if _, body := f.do(t, "GET", "/zh/task/"+itoa(late), nil, "pw"); strings.Contains(body, "/merge") {
		t.Error("从局域网打开的任务页不应有合并")
	}
	if resp := f.post(t, "/zh/task/"+itoa(late)+"/merge", url.Values{"into": {itoa(member)}}, f.srv.URL); resp.StatusCode != 404 {
		t.Errorf("从局域网合并任务: %d", resp.StatusCode)
	}

	f.local = true
	_, body := f.do(t, "GET", "/zh/task/"+itoa(late), nil, "pw")
	if !strings.Contains(body, "/task/"+itoa(late)+"/merge") || !strings.Contains(body, "#"+itoa(member)+" acme-site 账号接口") {
		t.Error("本机的任务页应有合并，能选同一项目的任务")
	}
	if strings.Contains(body, `value="`+itoa(blocked)+`"`) {
		t.Error("别的项目的任务不应出现在合并选项里")
	}
	resp := f.post(t, "/zh/task/"+itoa(late)+"/merge", url.Values{"into": {itoa(member)}}, f.srv.URL)
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/zh/task/"+itoa(member)+"?merged=1" {
		t.Fatalf("合并后应转到合并进去的那条: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, err := f.st.Task(late); err == nil {
		t.Error("合并后原来那条应删掉")
	}
	if _, body := f.do(t, "GET", "/zh/task/"+itoa(member)+"?merged=1", nil, "pw"); !strings.Contains(body, "已合并进这条任务") {
		t.Error("合并后应提示已合并")
	}
	if resp := f.post(t, "/zh/task/"+itoa(late)+"/merge", url.Values{"into": {itoa(member)}}, f.srv.URL); resp.StatusCode != 404 {
		t.Errorf("合并已经不在的任务: %d", resp.StatusCode)
	}
}

func TestMessageEditDelete(t *testing.T) {
	f := setup(t)
	body := "笔记导出能不能加上按标签筛选，每个月出月报要用，最好月底前有"
	add := func() int64 {
		id, err := f.st.AddMessage(store.Message{Project: "/w/acme-site", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	form := url.Values{"about": {"new"}, "project": {"acme-site"}, "body": {body + "，谢谢"}, "urgency": {"soon"}}

	// 从局域网：没有会话收到的能改、能删
	id := add()
	if _, page := f.do(t, "GET", "/zh/message", nil, "pw"); !strings.Contains(page, "/message/"+itoa(id)+"/edit") {
		t.Error("没有会话收到的留言应有编辑图标")
	}
	if resp, _ := f.do(t, "GET", "/zh/message/"+itoa(id)+"/edit", nil, "pw"); resp.StatusCode != 200 {
		t.Errorf("打开修改页: %d", resp.StatusCode)
	}
	if resp := f.post(t, "/zh/message/"+itoa(id)+"/edit", form, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "saved=1") {
		t.Fatalf("修改: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if m, _ := f.st.Message(id); m.Urgency != "soon" || !strings.HasSuffix(m.Body, "谢谢") {
		t.Errorf("没改上: %+v", m)
	}
	if resp := f.post(t, "/zh/message/"+itoa(id)+"/delete", url.Values{}, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "deleted=1") {
		t.Errorf("删除: %d", resp.StatusCode)
	}
	if _, err := f.st.Message(id); err == nil {
		t.Error("没删掉")
	}

	// 从局域网：会话收到后就不能动了
	id = add()
	f.st.Ack(id, "s1")
	if _, page := f.do(t, "GET", "/zh/message", nil, "pw"); strings.Contains(page, "/message/"+itoa(id)+"/edit") {
		t.Error("会话收到的留言不应有编辑图标")
	}
	if resp := f.post(t, "/zh/message/"+itoa(id)+"/edit", form, f.srv.URL); resp.StatusCode != 404 {
		t.Errorf("改会话收到的留言: %d", resp.StatusCode)
	}
	if resp := f.post(t, "/zh/message/"+itoa(id)+"/delete", url.Values{}, f.srv.URL); resp.StatusCode != 404 {
		t.Errorf("删会话收到的留言: %d", resp.StatusCode)
	}

	// 本机：会话收到的也能改、删
	f.local = true
	if resp := f.post(t, "/zh/message/"+itoa(id)+"/edit", form, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "saved=1") {
		t.Errorf("本机修改: %d", resp.StatusCode)
	}
	if resp := f.post(t, "/zh/message/"+itoa(id)+"/delete", url.Values{}, f.srv.URL); !strings.Contains(resp.Header.Get("Location"), "deleted=1") {
		t.Errorf("本机删除: %d", resp.StatusCode)
	}
}

func TestMessageUnsentOnly(t *testing.T) {
	f := setup(t)
	id, _ := f.st.AddMessage(store.Message{Body: "x"})
	f.st.Ack(id, "s1")
	if err := f.st.UpdateMessage(store.Message{ID: id, Body: "y"}, true); !errors.Is(err, store.ErrNotified) {
		t.Errorf("改: %v", err)
	}
	if err := f.st.DeleteMessage(id, true); !errors.Is(err, store.ErrNotified) {
		t.Errorf("删: %v", err)
	}
	if err := f.st.DeleteMessage(id+100, true); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("不存在的: %v", err)
	}
}

func TestConnections(t *testing.T) {
	f := setup(t)
	f.local = true
	calls := 0
	f.server.Ops.Connections = func(context.Context) (CLIStatus, CLIStatus) {
		calls++
		return CLIStatus{Installed: true, LoggedIn: true}, CLIStatus{Installed: true, LoggedIn: true, Workers: 2, Err: "cf workers list: boom"}
	}
	_, body := f.do(t, "GET", "/zh/settings", nil, "pw")
	if calls != 1 {
		t.Errorf("打开一次设置页查一次登录状态: %d", calls)
	}
	for _, s := range []string{"已登录", "2 个 Worker", "boom", "gh auth login", "cf auth login"} {
		if !strings.Contains(body, s) {
			t.Errorf("连接一节应包含 %q", s)
		}
	}
}

func TestSummarizeNowAPI(t *testing.T) {
	f := setup(t)
	var got []string
	f.server.Ops.Summarize = func(path string, delay time.Duration, end bool) {
		got = append(got, fmt.Sprintf("%s %s %v", path, delay, end))
	}
	body := `{"transcript":"/p/a.jsonl","delay":3}`
	call := func(origin string) int {
		req, _ := http.NewRequest("POST", f.srv.URL+"/api/summarize", strings.NewReader(body))
		req.SetBasicAuth("hourensou", "pw")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	f.local = true
	if code := call(""); code != http.StatusNoContent || len(got) != 1 || got[0] != "/p/a.jsonl 3s false" {
		t.Fatalf("本机钩子请求应转给整理器: %d %v", code, got)
	}
	body = `{"transcript":"/p/a.jsonl","delay":0,"end":true}`
	if code := call(""); code != http.StatusNoContent || len(got) != 2 || got[1] != "/p/a.jsonl 0s true" {
		t.Fatalf("会话关掉的请求要带上收尾: %d %v", code, got)
	}
	body = `{"transcript":"/p/a.jsonl","delay":3}`
	got = got[:1]
	if code := call(f.srv.URL); code != http.StatusNotFound {
		t.Errorf("带 Origin 的是浏览器发的，应拒: %d", code)
	}
	f.local = false
	if code := call(""); code != http.StatusNotFound || len(got) != 1 {
		t.Errorf("别的电脑不能调: %d %v", code, got)
	}
}

func TestLocalMessagePageMarksRead(t *testing.T) {
	f := setup(t)
	id, err := f.st.AddMessage(store.Message{Body: "月底前要交月报"})
	if err != nil {
		t.Fatal(err)
	}
	f.local = false
	f.do(t, "GET", "/zh/message", nil, "pw")
	if m, _ := f.st.Message(id); m.DeliveredAt != 0 {
		t.Fatal("从局域网打开反馈页不算开发者看到")
	}
	f.local = true
	f.do(t, "GET", "/zh/message", nil, "pw")
	if m, _ := f.st.Message(id); m.DeliveredAt == 0 || m.DeliveredSession != store.ReadOnPage {
		t.Fatalf("本机打开留言页就算看到了: %+v", m)
	}
}

func TestLabels(t *testing.T) {
	f := setup(t)
	f.local = true
	for _, id := range []int64{f.ids["member"], f.ids["late"]} {
		if err := f.st.UpdateTask(id, "", store.Patch{Source: ptr("山田")}); err != nil {
			t.Fatal(err)
		}
	}
	if _, page := f.do(t, "GET", "/zh/settings", nil, "pw"); !strings.Contains(page, `name="label" value="山田"`) || !strings.Contains(page, "2 条任务") {
		t.Fatal("设置页应列出用过的来源和任务数")
	}
	resp := f.post(t, "/zh/settings/labels", url.Values{"label": {"山田"}, "name:山田": {"山田さん"}}, f.srv.URL)
	if !strings.Contains(resp.Header.Get("Location"), "ok=labels") {
		t.Fatalf("改名: %s", resp.Header.Get("Location"))
	}
	if tk, _ := f.st.Task(f.ids["member"]); tk.Source != "山田さん" {
		t.Errorf("已有任务应一起改: %+v", tk)
	}
	if cfg, _ := config.Load(f.dir); cfg.Renamed("山田") != "山田さん" {
		t.Errorf("应记下改名，后台整理以后换名: %+v", cfg.SourceRenames)
	}

	if _, page := f.do(t, "GET", "/zh/settings", nil, "pw"); !strings.Contains(page, `name="pick" value="山田さん"`) || !strings.Contains(page, "/settings/labels/merge") {
		t.Fatal("每个来源前应有勾选框，并有合并、删除")
	}
	if err := f.st.UpdateTask(f.ids["late"], "", store.Patch{Source: ptr("客户反馈")}); err != nil {
		t.Fatal(err)
	}
	resp = f.post(t, "/zh/settings/labels/merge", url.Values{"pick": {"山田さん"}, "keep": {"山田さん"}}, f.srv.URL)
	if !strings.Contains(resp.Header.Get("Location"), "err=") {
		t.Fatalf("只勾一个不能合并: %s", resp.Header.Get("Location"))
	}
	resp = f.post(t, "/zh/settings/labels/merge", url.Values{"pick": {"山田さん", "客户反馈"}, "keep": {"别的名字"}}, f.srv.URL)
	if !strings.Contains(resp.Header.Get("Location"), "err=") {
		t.Fatalf("保留的名字要在勾选的里面: %s", resp.Header.Get("Location"))
	}
	resp = f.post(t, "/zh/settings/labels/merge", url.Values{"pick": {"山田さん", "客户反馈"}, "keep": {"客户反馈"}}, f.srv.URL)
	if !strings.Contains(resp.Header.Get("Location"), "ok=labels_merged") {
		t.Fatalf("合并: %s", resp.Header.Get("Location"))
	}
	if tk, _ := f.st.Task(f.ids["member"]); tk.Source != "客户反馈" {
		t.Errorf("合并后已有任务应改成保留的名字: %+v", tk)
	}
	if cfg, _ := config.Load(f.dir); cfg.Renamed("山田") != "客户反馈" || cfg.Renamed("山田さん") != "客户反馈" {
		t.Errorf("合并应跟改名一样记进设置: %+v", cfg.SourceRenames)
	}

	resp = f.post(t, "/zh/settings/labels/delete", url.Values{}, f.srv.URL)
	if !strings.Contains(resp.Header.Get("Location"), "err=") {
		t.Fatalf("没勾选不能删除: %s", resp.Header.Get("Location"))
	}
	resp = f.post(t, "/zh/settings/labels/delete", url.Values{"pick": {"客户反馈"}}, f.srv.URL)
	if !strings.Contains(resp.Header.Get("Location"), "ok=labels_deleted") {
		t.Fatalf("删除: %s", resp.Header.Get("Location"))
	}
	for _, id := range []int64{f.ids["member"], f.ids["late"]} {
		if tk, _ := f.st.Task(id); tk.Source != "" {
			t.Errorf("删除后已有任务上的来源应清空: %+v", tk)
		}
	}
	if cfg, _ := config.Load(f.dir); cfg.Renamed("客户反馈") != "" || cfg.Renamed("山田") != "" {
		t.Errorf("删掉的名字和以前并进来的名字，后台整理以后都不再记: %+v", cfg.SourceRenames)
	}

	form := url.Values{"title": {"标签系统改版"}, "status": {"doing"}, "stage": {"dev"}, "progress": {"10"}, "source": {" 客户反馈 · 山田 "}}
	if resp := f.post(t, fmt.Sprintf("/zh/task/%d/edit", f.ids["member"]), form, f.srv.URL); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("编辑: %d", resp.StatusCode)
	}
	if tk, _ := f.st.Task(f.ids["member"]); tk.Source != "客户反馈 · 山田" {
		t.Errorf("编辑页应能逐条改来源: %+v", tk)
	}

	// 每个标签一个 source，输入框里没按回车的字也是 source，可能还带着「、」
	form.Set("source", "佐藤さん")
	form.Add("source", "山田さん")
	form.Add("source", "鈴木さん、佐藤さん")
	form.Add("source", "")
	if resp := f.post(t, fmt.Sprintf("/zh/task/%d/edit", f.ids["member"]), form, f.srv.URL); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("编辑: %d", resp.StatusCode)
	}
	if tk, _ := f.st.Task(f.ids["member"]); tk.Source != "佐藤さん、山田さん、鈴木さん" {
		t.Errorf("几个人的来源按顺序存、去重: %q", tk.Source)
	}
	_, body := f.do(t, "GET", fmt.Sprintf("/zh/task/%d/edit", f.ids["member"]), nil, "pw")
	for _, n := range []string{"佐藤さん", "山田さん", "鈴木さん"} {
		if !strings.Contains(body, `<input type="hidden" name="source" value="`+n+`">`) {
			t.Errorf("编辑页应把 %s 显示成一个标签", n)
		}
	}
	if !strings.Contains(body, `<option value="山田さん">`) {
		t.Error("编辑页应提示用过的来源")
	}
	_, body = f.do(t, "GET", "/zh/settings", nil, "pw")
	if !strings.Contains(body, `value="鈴木さん"`) || strings.Contains(body, `value="佐藤さん、山田さん、鈴木さん"`) {
		t.Error("设置页的来源应按人列")
	}
}

func TestUALabel(t *testing.T) {
	langs, err := loadLangs()
	if err != nil {
		t.Fatal(err)
	}
	l := langs["zh"]
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0":           "Edge · Windows",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36":                   "Chrome · macOS",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Mobile/15E148 Safari/604.1": "Safari · iPhone",
		"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36":                   "Chrome · Android",
		"Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0":                                                                  "Firefox · Linux",
		"curl/8.7.1": "其他浏览器",
	} {
		if got := uaLabel(l, ua); got != want {
			t.Errorf("%s → %q，应为 %q", ua, got, want)
		}
	}
}

func TestVisitors(t *testing.T) {
	f := setup(t)
	f.do(t, "GET", "/zh/", nil, "pw")
	f.local = true
	f.do(t, "GET", "/zh/week", nil, "pw")
	vs, _ := f.st.Visitors()
	if len(vs) != 1 || vs[0].Last.Path != "/zh/" || vs[0].Last.IP != "127.0.0.1" {
		t.Fatalf("只记别的电脑打开的页面: %+v", vs)
	}
	if _, page := f.do(t, "GET", "/zh/settings/visitors", nil, "pw"); !strings.Contains(page, `name="name:127.0.0.1"`) || !strings.Contains(page, "刚刚在看") || !strings.Contains(page, "打开 1 次") {
		t.Fatal("访客页应列出访客、次数，刚打开过的标「刚刚在看」")
	}
	if _, page := f.do(t, "GET", "/zh/settings", nil, "pw"); strings.Contains(page, `name="name:127.0.0.1"`) {
		t.Error("访客不再放在设置页")
	}
	resp := f.post(t, "/zh/settings/visitors", url.Values{"ip": {"127.0.0.1"}, "name:127.0.0.1": {" 山田 "}}, f.srv.URL)
	if resp.Header.Get("Location") != "/zh/settings/visitors?ok=1" {
		t.Fatalf("保存名字: %s", resp.Header.Get("Location"))
	}
	if cfg, _ := config.Load(f.dir); cfg.Visitors["127.0.0.1"] != "山田" {
		t.Errorf("名字应存进设置: %+v", cfg.Visitors)
	}
	if _, page := f.do(t, "GET", "/zh/settings/visitors?ip=127.0.0.1", nil, "pw"); !strings.Contains(page, `value="山田"`) || !strings.Contains(page, "山田 的访问记录") || !strings.Contains(page, `title="127.0.0.1">山田</a>`) {
		t.Error("起了名字后，访客和访问记录都显示名字；按 IP 筛选时标题写名字")
	}
	f.local = false
	if resp, _ := f.do(t, "GET", "/zh/settings/visitors", nil, "pw"); resp.StatusCode == http.StatusOK {
		t.Error("访客页只给本机看")
	}
	f.local = true
	if _, page := f.do(t, "GET", "/zh/", nil, "pw"); strings.Contains(page, "/zh/settings/visitors") {
		t.Error("访客只在设置页里切换，不放进页头导航")
	}
	if _, page := f.do(t, "GET", "/zh/settings", nil, "pw"); !strings.Contains(page, `href="/zh/settings/visitors"`) {
		t.Error("设置页应有访客标签")
	}
}

func TestVisitsPaging(t *testing.T) {
	f := setup(t)
	f.local = true
	for i := range visitsPerPage + 5 {
		f.st.AddVisit(store.Visit{At: int64(1000 + i), IP: "192.0.2.20", Path: "/zh/", UA: "x"})
	}
	_, page := f.do(t, "GET", "/zh/settings/visitors", nil, "pw")
	if !strings.Contains(page, `href="/zh/settings/visitors?page=2#log"`) || strings.Contains(page, "较新") {
		t.Fatal("第一页应有「较早」，没有「较新」")
	}
	_, page = f.do(t, "GET", "/zh/settings/visitors?page=2", nil, "pw")
	if n := strings.Count(page, "<tr><td"); n != 5 || !strings.Contains(page, `href="/zh/settings/visitors#log">← 较新`) {
		t.Errorf("第二页应剩 5 条并能翻回第一页: %d 条", n)
	}
}
