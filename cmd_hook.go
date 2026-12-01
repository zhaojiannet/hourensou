package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/proc"
)

type hookInput struct {
	SessionID            string `json:"session_id"`
	Cwd                  string `json:"cwd"`
	TranscriptPath       string `json:"transcript_path"`
	Source               string `json:"source"`
	LastAssistantMessage string `json:"last_assistant_message"`
	StopHookActive       bool   `json:"stop_hook_active"`
	ToolInput            struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

func cmdHook(args []string) error {
	if len(args) != 1 {
		return errUsage
	}
	var in hookInput
	if err := json.NewDecoder(os.Stdin).Decode(&in); err != nil {
		return fmt.Errorf("read hook input: %w", err)
	}
	dir := os.Getenv("CLAUDE_PLUGIN_DATA")
	if dir == "" {
		return errors.New("CLAUDE_PLUGIN_DATA is not set; hooks must run from the plugin")
	}
	e, err := openEnvAt(dir)
	if err != nil {
		return err
	}
	defer e.close()
	switch args[0] {
	case "session-start":
		return e.sessionStart(os.Stdout, in)
	case "stop":
		// 插件加载前就开着的会话、重启电脑后还没开新会话时，没有 SessionStart 拉起页面服务，靠这里补上
		ensureServer(e.dataDir, e.cfg)
		if err := e.stop(os.Stdout, in); err != nil {
			return err
		}
		e.summarizeNow(in, stopDelay, false)
		return nil
	case "prompt":
		e.summarizeNow(in, promptDelay, false)
		return nil
	case "session-end":
		e.summarizeNow(in, 0, true)
		return nil
	case "commit":
		return e.commit(os.Stdout, in)
	}
	return errUsage
}

func (e *env) sessionStart(w io.Writer, in hookInput) error {
	// Bash 工具里调 hourensou 时靠这个找到数据目录
	if err := paths.RememberDataDir(e.dataDir); err != nil {
		return err
	}
	cwd := in.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	project, shown := e.shownProject(cwd)
	var notes []string
	if note := ensureServer(e.dataDir, e.cfg); note != "" {
		notes = append(notes, note)
	}
	if !shown {
		return writeHook(w, "SessionStart", notes, "")
	}
	if p, err := e.claude(); err == nil {
		if err := e.st.RegisterProc(p.PID, p.Started, in.SessionID, project); err != nil {
			return err
		}
	} else {
		notes = append(notes, "Hourensou 找不到 Claude 进程，这个会话里运行 hourensou task 时认不出是哪个会话："+err.Error())
	}
	msg, err := e.unreadNote(project)
	if err != nil {
		return err
	}
	return writeHook(w, "SessionStart", notes, msg)
}

// commit 在 Bash 里跑过 git 命令后检查：是提交、又有没看的留言，就提醒用户一句。
// 只提醒用户、不告诉 Claude：留言等用户干完手上的活自己去页面上看，不打断 Claude 正在做的事
func (e *env) commit(w io.Writer, in hookInput) error {
	if !gitCommit.MatchString(in.ToolInput.Command) {
		return nil
	}
	project, shown := e.shownProject(in.Cwd)
	if !shown {
		return nil
	}
	msg, err := e.unreadNote(project)
	if err != nil || msg == "" {
		return err
	}
	return writeHook(w, "PostToolUse", nil, msg)
}

// 钩子的 if 条件只能筛到「有 git 命令」，这里再认出其中的提交：git commit、git -C 目录 commit 都算
var gitCommit = regexp.MustCompile(`\bgit(\s+-[cC]\s+\S+|\s+--?[a-z][\w-]*(=\S+)?)*\s+commit\b`)

// unreadNote 是给用户看的未读留言提醒，没有未读时返回空字符串
func (e *env) unreadNote(project string) (string, error) {
	n, err := e.unread(project)
	if err != nil || n == 0 {
		return "", err
	}
	return fmt.Sprintf("Hourensou：有 %d 条反馈没看，打开 %s 查看", n, localURL(e.cfg.Port, "/zh/message")), nil
}

// register 登记没跑过 SessionStart 的会话：/reload-plugins 加载插件时不会补跑 SessionStart，
// 这种会话的 Claude 进程不在 claude_procs 里，不登记的话 Bash 里运行 hourensou 时认不出是哪个会话。
func (e *env) register(session, project string) error {
	p, err := e.claude()
	if err != nil {
		return nil
	}
	pr, ok, err := e.st.ProcByPID(p.PID)
	if err != nil || (ok && pr.Started == p.Started && pr.Session == session) {
		return err
	}
	return e.st.RegisterProc(p.PID, p.Started, session, project)
}

func (e *env) unread(project string) (int, error) {
	msgs, err := e.st.Pending()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range msgs {
		if m.Project == "" || m.Project == project {
			n++
		}
	}
	return n, nil
}

// writeHook 输出钩子结果：context 交给 Claude，userMsg 只显示给用户（systemMessage）
func writeHook(w io.Writer, event string, context []string, userMsg string) error {
	out := map[string]any{}
	if len(context) > 0 {
		out["hookSpecificOutput"] = map[string]any{"hookEventName": event, "additionalContext": strings.Join(context, "\n\n")}
	}
	if userMsg != "" {
		out["systemMessage"] = userMsg
	}
	if len(out) == 0 {
		return nil
	}
	return json.NewEncoder(w).Encode(out)
}

const keepRecord = 90 * 24 * time.Hour

// 钩子触发时对话文件里还没有这一轮的内容：用户的话要等发给模型前才写进去，Claude 的回答答完才写完。
// 晚几秒再整理，让这一轮刚开始做什么、做完了什么都在文件里
const (
	promptDelay = 15 * time.Second
	stopDelay   = 3 * time.Second
)

// summarizeNow 请页面服务马上整理这个会话，进度页跟着对话走，不等会话空下来。
// end 为真是会话关掉了，整理完再收尾。SessionEnd 钩子默认只给 1.5 秒，这里只发请求，活由页面服务干。
// 服务没开、请求失败都不管：后台照样每分钟扫一遍，会话空下来 2 分钟也会整理，进程没了也会收尾
func (e *env) summarizeNow(in hookInput, delay time.Duration, end bool) {
	_, shown := e.shownProject(in.Cwd)
	if !shown || in.TranscriptPath == "" {
		return
	}
	body, err := json.Marshal(map[string]any{"transcript": in.TranscriptPath, "delay": int(delay / time.Second), "end": end})
	if err != nil {
		return
	}
	req, err := http.NewRequest("POST", localURL(e.cfg.Port, "/api/summarize"), strings.NewReader(string(body)))
	if err != nil {
		return
	}
	req.SetBasicAuth("hourensou", pagePassword(e.cfg))
	if resp, err := (&http.Client{Timeout: time.Second}).Do(req); err == nil {
		resp.Body.Close()
	}
}

func (e *env) stop(w io.Writer, in hookInput) error {
	project, shown := e.shownProject(in.Cwd)
	if !shown || in.SessionID == "" {
		return nil
	}
	if _, err := e.st.RecordReply(in.SessionID, project, in.LastAssistantMessage); err != nil {
		return err
	}
	if err := e.st.PruneRecords(e.st.Now().Add(-keepRecord).Unix()); err != nil {
		return err
	}
	return e.register(in.SessionID, project)
}

// ensureServer 确认页面服务在跑、是当前这版程序、密码设置跟现在一致；不是就（重新）启动。
// 返回要告诉 Claude 的提示，没有问题时返回空字符串。
func ensureServer(dataDir string, cfg config.Config) string {
	port, password := cfg.Port, pagePassword(cfg)
	current := func(h healthz) bool {
		return h.status == http.StatusOK && h.build == build && h.auth == (password != "")
	}
	h := health(port, password)
	switch {
	case current(h):
		return ""
	case h.status == http.StatusOK || h.status == http.StatusUnauthorized:
		// 旧程序，或者密码改过、加上或去掉了（旧服务用旧密码，会回 401）
		stopServer(dataDir, port)
	case h.status != 0:
		return fmt.Sprintf("Hourensou 的页面服务起不来：端口 %d 被别的程序占用。用 hourensou config port <端口> 换一个。", port)
	}
	if err := startServer(dataDir); err != nil {
		return "Hourensou 的页面服务启动失败：" + err.Error()
	}
	for range 10 {
		time.Sleep(150 * time.Millisecond)
		if current(health(port, password)) {
			return ""
		}
	}
	return "Hourensou 的页面服务启动后没有响应，详情见 " + paths.ServeLog(dataDir)
}

type healthz struct {
	status int // 连不上为 0，能连上但不是我们的服务为 -1
	build  string
	auth   bool
}

// shownProject 返回 cwd 所属的项目，shown 为假表示这个项目在设置里隐藏了，或者在临时目录里，钩子什么都不做
func (e *env) shownProject(cwd string) (project string, shown bool) {
	project, _ = paths.ProjectRoot(cwd)
	return project, !e.cfg.Excluded(project) && !e.skip(project)
}

// localURL 是本机页面服务上的地址
func localURL(port int, path string) string { return fmt.Sprintf("http://127.0.0.1:%d%s", port, path) }

func health(port int, password string) healthz {
	req, err := http.NewRequest("GET", localURL(port, "/healthz"), nil)
	if err != nil {
		return healthz{}
	}
	req.SetBasicAuth("hourensou", password)
	resp, err := (&http.Client{Timeout: time.Second}).Do(req)
	if err != nil {
		return healthz{}
	}
	defer resp.Body.Close()
	var body struct {
		Build string `json:"build"`
		Auth  bool   `json:"auth"`
	}
	if resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&body) != nil {
		return healthz{status: -1}
	}
	return healthz{status: resp.StatusCode, build: body.Build, auth: body.Auth}
}

func stopServer(dataDir string, port int) {
	b, err := os.ReadFile(paths.ServePID(dataDir))
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	// 进程号可能已经被别的程序复用，确认是 hourensou 才发信号
	if err != nil || proc.Comm(pid) != "hourensou" {
		return
	}
	syscall.Kill(pid, syscall.SIGTERM)
	for range 30 {
		time.Sleep(100 * time.Millisecond)
		if health(port, "").status == 0 {
			return
		}
	}
}

func startServer(dataDir string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(paths.ServeLog(dataDir), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer logf.Close()
	cmd := exec.Command(exe, "serve")
	// 标准输出不能连着钩子的管道，否则 Claude Code 会一直等钩子输出结束
	cmd.Stdout, cmd.Stderr = logf, logf
	// 新建会话组，脱离钩子进程，会话退出后继续运行
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
