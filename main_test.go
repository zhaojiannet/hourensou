package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/proc"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func testEnv(t *testing.T) *env {
	t.Helper()
	e, err := openEnvAt(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.close)
	e.claude = func() (proc.Info, error) { return proc.Info{}, errors.New("no claude in tests") }
	e.skip = func(string) bool { return false }
	return e
}

func TestPatchFlags(t *testing.T) {
	p, err := newPatchFlags("update").parse([]string{"--status", "doing", "--stage", "commit", "--wait", "等部署", "--progress", "0", "--commit", "a", "--commit", "b", "--private"})
	if err != nil {
		t.Fatal(err)
	}
	if *p.Status != store.Doing || *p.Stage != store.Commit || *p.WaitNote != "等部署" || p.Progress == nil || *p.Progress != 0 || len(p.Commits) != 2 || !*p.Private {
		t.Fatalf("patch = %+v", p)
	}
	if p.Title != nil || p.Due != nil {
		t.Fatal("没给的参数不应改")
	}
	if p, _ := newPatchFlags("x").parse([]string{"--stage", "dev"}); p.Stage == nil || *p.Stage != store.Dev {
		t.Fatalf("--stage dev 应设回开发中: %+v", p)
	}
	for _, args := range [][]string{
		{"--status", "later"},
		{"--status", "waiting"},
		{"--stage", "push"},
		{"--stage", "deploy"},
		{"--private", "--public"},
		{"--log", "多个", "词"},
	} {
		if _, err := newPatchFlags("x").parse(args); err == nil {
			t.Errorf("%v: 应报错", args)
		}
	}
	p, _ = newPatchFlags("x").parse([]string{"--no-wait"})
	if p.WaitTask == nil || *p.WaitTask != 0 || p.WaitNote == nil || *p.WaitNote != "" {
		t.Fatalf("--no-wait: %+v", p)
	}
}

func TestListAndShowStage(t *testing.T) {
	e := testEnv(t)
	doing, commit, note := store.Doing, store.Commit, "等客户确认格式"
	a, err := e.st.AddTask("/p", "", store.Patch{Title: ptrS("笔记导出"), Status: &doing, Stage: &commit, WaitNote: &note})
	if err != nil {
		t.Fatal(err)
	}
	e.st.AddTask("/p", "", store.Patch{Title: ptrS("账号接口"), Status: &doing})
	var out bytes.Buffer
	if err := e.list(&out, true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "[doing/commit 0%] 笔记导出  (blocked)") ||
		!strings.Contains(lines[1], "[doing 0%] 账号接口") || strings.Contains(lines[1], "blocked") {
		t.Fatalf("list 应显示阶段和受阻:\n%s", out.String())
	}
	out.Reset()
	if err := e.show(&out, a); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "stage:     commit") || !strings.Contains(s, "blocked:   等客户确认格式") {
		t.Fatalf("show 应显示阶段和受阻:\n%s", s)
	}
}

func TestStopNeverBlocks(t *testing.T) {
	e := testEnv(t)
	in := hookInput{SessionID: "s1", Cwd: t.TempDir(), LastAssistantMessage: "ok"}
	var out bytes.Buffer
	for range 8 {
		if err := e.stop(&out, in); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("进度由后台整理，回复结束时不应拦: %s", out.String())
	}
}

func TestStopSkipsExcluded(t *testing.T) {
	e := testEnv(t)
	dir := t.TempDir()
	root, _ := paths.ProjectRoot(dir)
	e.cfg = config.Config{Exclude: []string{root}}
	var out bytes.Buffer
	for range 6 {
		if err := e.stop(&out, hookInput{SessionID: "s1", Cwd: dir}); err != nil {
			t.Fatal(err)
		}
	}
	if out.Len() != 0 {
		t.Fatalf("隐藏的项目不应拦: %s", out.String())
	}
	if n, _ := e.st.RecordReply("s1", "", ""); n != 1 {
		t.Fatalf("隐藏的项目不应记录回复，前面已记 %d 次", n-1)
	}
}

func TestSessionKeepsStartProject(t *testing.T) {
	e := testEnv(t)
	// 假装页面服务已经在跑，免得 sessionStart 去启动它
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"build":%q,"auth":%t}`, build, pagePassword(e.cfg) != "")
	}))
	defer srv.Close()
	e.cfg.Port = srv.Listener.Addr().(*net.TCPAddr).Port
	pid := 4242
	e.claude = func() (proc.Info, error) { return proc.Info{PID: pid, Started: "Tue Dec  1 09:00:00 2026"}, nil }
	root := paths.Clean(t.TempDir())
	sub, repo := filepath.Join(root, "export"), filepath.Join(root, "app")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "init", "-q", repo)
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	check := func(when string) {
		t.Helper()
		if pr, _, err := e.st.ProcByPID(pid); err != nil || pr.Project != root {
			t.Fatalf("%s：登记的项目应是 %s，实际 %+v, %v", when, root, pr, err)
		}
	}
	var out bytes.Buffer
	for _, dir := range []string{root, sub, repo} {
		if err := e.sessionStart(&out, hookInput{SessionID: "s1", Cwd: dir, TranscriptPath: path}); err != nil {
			t.Fatal(err)
		}
		check("SessionStart 在 " + dir)
		// 会话刚开始时还没有记录文件
		if err := os.WriteFile(path, fmt.Appendf(nil, "{\"type\":\"mode\"}\n{\"cwd\":%q}\n", root), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// 恢复的会话换了进程，又没跑 SessionStart，由 Stop 登记
	pid = 4343
	if err := e.stop(&out, hookInput{SessionID: "s1", Cwd: repo, TranscriptPath: path}); err != nil {
		t.Fatal(err)
	}
	check("Stop 在仓库里")

	for dir, want := range map[string]string{root: root, sub: root, repo: repo} {
		if p, shown, err := e.shownProject(path, dir); err != nil || !shown || p != want {
			t.Fatalf("在 %s 时应算 %s，实际 %s, %t, %v", dir, want, p, shown, err)
		}
	}
	e.cfg.Exclude = []string{root}
	if _, shown, err := e.shownProject(path, sub); err != nil || shown {
		t.Fatalf("启动时的项目隐藏了，进子目录也不该显示: %t, %v", shown, err)
	}
	if _, shown, err := e.shownProject(path, repo); err != nil || !shown {
		t.Fatalf("隐藏的目录下面的 git 仓库是另一个项目，照常显示: %t, %v", shown, err)
	}
}

func TestHooksSkipScratch(t *testing.T) {
	e := testEnv(t)
	e.skip = scratch
	e.claude = func() (proc.Info, error) { return proc.Info{PID: 4242, Started: "Tue Dec  1 09:00:00 2026"}, nil }
	in := hookInput{SessionID: "s1", Cwd: t.TempDir()}
	if _, shown, err := e.shownProject(in.TranscriptPath, in.Cwd); err != nil || shown {
		t.Fatal("临时目录不应算要记的项目")
	}
	var out bytes.Buffer
	if err := e.stop(&out, in); err != nil {
		t.Fatal(err)
	}
	if roots, _ := e.st.Projects(); len(roots) != 0 {
		t.Fatalf("临时目录里的会话不应记成项目: %v", roots)
	}
	if _, ok, _ := e.st.ProcByPID(4242); ok {
		t.Fatal("临时目录里的会话不应登记进程")
	}
}

func TestCommitHookReminds(t *testing.T) {
	for cmd, want := range map[string]bool{
		`git commit -m "x"`: true, "git -C /w/p commit -F msg": true, "cd /w/p && git add . && git commit": true,
		"git -c user.name=a commit": true, "git --no-pager commit": true,
		"git status": false, "git log --grep commit": false, "git push": false,
	} {
		if gitCommit.MatchString(cmd) != want {
			t.Errorf("%q 认成提交 = %v", cmd, !want)
		}
	}
	e := testEnv(t)
	in := hookInput{Cwd: t.TempDir()}
	in.ToolInput.Command = "git commit -m x"
	var out bytes.Buffer
	if err := e.commit(&out, in); err != nil || out.Len() != 0 {
		t.Fatalf("没有留言不提醒: %q %v", out.String(), err)
	}
	e.st.AddMessage(store.Message{Body: "月底前要交月报"})
	if err := e.commit(&out, in); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	json.Unmarshal(out.Bytes(), &got)
	if msg, _ := got["systemMessage"].(string); !strings.Contains(msg, "1 条反馈没看") || got["hookSpecificOutput"] != nil {
		t.Fatalf("提交后只提醒用户，不告诉 Claude: %s", out.String())
	}
	out.Reset()
	in.ToolInput.Command = "git status"
	if e.commit(&out, in); out.Len() != 0 {
		t.Errorf("不是提交不提醒: %s", out.String())
	}
}

func TestHookSummarizeNow(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, r.URL.Path+" "+string(b))
	}))
	defer srv.Close()
	e := testEnv(t)
	u, _ := url.Parse(srv.URL)
	e.cfg.Port, _ = strconv.Atoi(u.Port())
	dir := t.TempDir()
	e.summarizeNow(hookInput{Cwd: dir, TranscriptPath: "/p/s1.jsonl"}, stopDelay, false)
	if len(got) != 1 || got[0] != `/api/summarize {"delay":3,"end":false,"transcript":"/p/s1.jsonl"}` {
		t.Fatalf("钩子应请页面服务马上整理: %v", got)
	}
	e.summarizeNow(hookInput{Cwd: dir, TranscriptPath: "/p/s1.jsonl"}, 0, true)
	if len(got) != 2 || got[1] != `/api/summarize {"delay":0,"end":true,"transcript":"/p/s1.jsonl"}` {
		t.Fatalf("会话关掉时请页面服务整理完收尾: %v", got)
	}
	got = got[:1]
	root, _ := paths.ProjectRoot(dir)
	e.cfg.Exclude = []string{root}
	e.summarizeNow(hookInput{Cwd: dir, TranscriptPath: "/p/s1.jsonl"}, stopDelay, false)
	if len(got) != 1 {
		t.Errorf("隐藏的项目不整理: %v", got)
	}
}

func TestInboxFilters(t *testing.T) {
	e := testEnv(t)
	e.st.AddMessage(store.Message{Body: "本项目", Project: "/a"})
	e.st.AddMessage(store.Message{Body: "别的项目", Project: "/b"})
	e.st.AddMessage(store.Message{Body: "项目未定"})
	var out bytes.Buffer
	if err := e.inbox(&out, "/a"); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"本项目", "项目未定"} {
		if !strings.Contains(s, want) {
			t.Errorf("应列出 %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "别的项目") {
		t.Errorf("不应列出别的项目:\n%s", s)
	}
}

func TestInboxListsImagePathsForClaudeToRead(t *testing.T) {
	e := testEnv(t)
	e.st.AddMessage(store.Message{Body: "看截图", Project: "/a", Images: []store.Image{{File: "x.png"}}})
	var out bytes.Buffer
	if err := e.inbox(&out, "/a"); err != nil {
		t.Fatal(err)
	}
	want := "    image: " + filepath.Join(paths.Uploads(e.dataDir), "x.png") + "\n"
	if s := out.String(); !strings.Contains(s, want) {
		t.Fatalf("应列出图片的绝对路径:\n%s", s)
	}
}

func ptrS(s string) *string { return &s }

func TestPagePassword(t *testing.T) {
	t.Setenv(passwordEnv, "pw")
	if got := pagePassword(config.Config{}); got != "pw" {
		t.Fatalf("没关密码时应该用设置里的密码，got %q", got)
	}
	if got := pagePassword(config.Config{NoPassword: true}); got != "" {
		t.Fatalf("password off 后不应该要密码，got %q", got)
	}
}

func TestStopRegistersLateSession(t *testing.T) {
	e := testEnv(t)
	e.claude = func() (proc.Info, error) { return proc.Info{PID: 4242, Started: "Tue Dec  1 09:00:00 2026"}, nil }
	var out bytes.Buffer
	if err := e.stop(&out, hookInput{SessionID: "late", Cwd: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Fatalf("不应输出: %s", out.String())
	}
	if pr, ok, _ := e.st.ProcByPID(4242); !ok || pr.Session != "late" {
		t.Fatalf("没跑过 SessionStart 的会话也要登记，好收留言: %+v", pr)
	}
}

func TestStaleSessionLeavesServerAloneSoPageDoesNotFlipBetweenVersions(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	record := filepath.Join(claudeDir, "plugins", "installed_plugins.json")
	if err := os.MkdirAll(filepath.Dir(record), 0o700); err != nil {
		t.Fatal(err)
	}
	install := func(path string) {
		t.Helper()
		b := fmt.Appendf(nil, `{"version":2,"plugins":{"hourensou@hourensou":[{"scope":"user","installPath":%q}]}}`, path)
		if err := os.WriteFile(record, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"build":"other","auth":false}`)
	}))
	defer srv.Close()
	cfg := config.Config{Port: srv.Listener.Addr().(*net.TCPAddr).Port}
	// serve.log 占成目录，要换服务时 startServer 打不开日志就返回错误，不会真去启动
	dataDir := func(name string) string {
		d := filepath.Join(t.TempDir(), name)
		if err := os.MkdirAll(paths.ServeLog(d), 0o700); err != nil {
			t.Fatal(err)
		}
		return d
	}
	replaces := func(dir string) bool {
		t.Helper()
		return strings.Contains(ensureServer(dir, cfg), "启动失败")
	}

	install(filepath.Join(t.TempDir(), "0.9.9"))
	if replaces(dataDir("hourensou-hourensou")) {
		t.Fatal("本程序不是当前安装版，不应去换跑着的服务")
	}
	if !replaces(dataDir("hourensou-inline")) {
		t.Fatal("--plugin-dir 加载的程序不在安装记录里，服务版本不同就该换")
	}
	t.Setenv(passwordEnv, "pw")
	if !replaces(dataDir("hourensou-hourensou")) {
		t.Fatal("跑着的服务没密码而设置里有，过时的会话也要换掉它")
	}
	t.Setenv(passwordEnv, "")

	install(filepath.Dir(exe))
	if !replaces(dataDir("hourensou-hourensou")) {
		t.Fatal("本程序是当前安装版，应该换掉不同版本的服务")
	}
	os.Remove(record)
	if !replaces(dataDir("hourensou-hourensou")) {
		t.Fatal("读不到安装记录时服务版本不同就该换")
	}
}

func TestServeLeavesPIDFileWhenPortTakenSoRunningServerCanStillBeStopped(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_PLUGIN_DATA", dir)
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := (config.Config{Port: ln.Addr().(*net.TCPAddr).Port}).Save(dir); err != nil {
		t.Fatal(err)
	}
	pidFile := paths.ServePID(dir)
	if err := os.WriteFile(pidFile, []byte("999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := cmdServe(nil); err == nil {
		t.Fatal("端口被占时应该启动失败")
	}
	if b, err := os.ReadFile(pidFile); err != nil || string(b) != "999\n" {
		t.Fatalf("跑着的服务的进程号应该留着，got %q, %v", b, err)
	}
}
