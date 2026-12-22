package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/proc"
	"github.com/zhaojiannet/hourensou/internal/store"
	"github.com/zhaojiannet/hourensou/internal/transcript"
)

// testSummarizer 建一个假的 ~/.claude/projects，run 换成直接返回给定结果，并记下发给模型的内容
func testSummarizer(t *testing.T, e *env, reply func(prompt string) (string, error)) (*summarizer, *[]string) {
	t.Helper()
	var prompts []string
	s := &summarizer{e: e, dir: t.TempDir(), since: e.st.Now().Add(-time.Hour), retry: map[string]time.Time{},
		kick: make(chan struct{}, 1), now: map[string]bool{}, reviewed: map[string]string{}, skip: func(string) bool { return false },
		alive: func(proc.Info) bool { return true },
		run: func(_ context.Context, _, _, prompt, _ string) ([]byte, error) {
			prompts = append(prompts, prompt)
			out, err := reply(prompt)
			return []byte(out), err
		}}
	// 每天复查跟钟点有关，默认关掉，免得测试结果随运行时间变；要测它的测试自己删掉这条
	s.retry[metaReview] = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
	return s, &prompts
}

// writeTranscript 写一个会话记录文件，并把修改时间往前拨，当作会话已经闲下来
func writeTranscript(t *testing.T, s *summarizer, session, cwd string, at time.Time, lines ...string) string {
	t.Helper()
	dir := filepath.Join(s.dir, "-w-proj")
	os.MkdirAll(dir, 0o700)
	path := filepath.Join(dir, session+".jsonl")
	var b strings.Builder
	for i, text := range lines {
		ts := at.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339)
		if strings.HasPrefix(text, "claude:") {
			fmt.Fprintf(&b, `{"type":"assistant","sessionId":%q,"cwd":%q,"timestamp":%q,"message":{"content":[{"type":"text","text":%q}]}}`+"\n",
				session, cwd, ts, strings.TrimPrefix(text, "claude:"))
			continue
		}
		fmt.Fprintf(&b, `{"type":"user","sessionId":%q,"cwd":%q,"entrypoint":"cli","timestamp":%q,"origin":{"kind":"human"},"message":{"content":%q}}`+"\n",
			session, cwd, ts, text)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(b.String())
	f.Close()
	old := s.e.st.Now().Add(-config.DefaultIdleMinutes*time.Minute - time.Second)
	os.Chtimes(path, old, old)
	return path
}

func TestSummarizeAddsTask(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "fix: 笔记导出分批查询")
	sha := strings.TrimSpace(gitRun(t, root, "rev-parse", "--short", "HEAD"))
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"add","title":"笔记导出变快","status":"done","progress":100,"log":"改成分批查询并提交","commits":[%q,"deadbee"]}]}`, sha), nil
	})
	now := e.st.Now()
	path := writeTranscript(t, s, "s1", root, now.Add(-10*time.Minute), "笔记导出太慢，查一下", "claude:改好了，已经提交")
	s.tick(context.Background())

	if len(*prompts) != 1 {
		t.Fatalf("应调用一次模型，实际 %d 次", len(*prompts))
	}
	p := (*prompts)[0]
	if !strings.Contains(p, "笔记导出太慢") || !strings.Contains(p, sha) || !strings.Contains(p, "还没推送") {
		t.Fatalf("发给模型的内容缺东西:\n%s", p)
	}
	tasks, _ := e.st.Tasks(root)
	if len(tasks) != 1 {
		t.Fatalf("tasks = %+v", tasks)
	}
	tk := tasks[0]
	// 提交还没推送，按 holdDone 记成进行中·待推送，推送后由页面服务自动完成
	if tk.Title != "笔记导出变快" || tk.Status != store.Doing || tk.Stage != store.Push || !tk.AutoDone || tk.LastSession != "s1" {
		t.Fatalf("task = %+v", tk)
	}
	if cs, _ := e.st.Commits(tk.ID); len(cs) != 1 || cs[0] != sha {
		t.Fatalf("只能挂列表里有的提交，commits = %v", cs)
	}
	off, _, _ := e.st.TranscriptOffset(path)
	if fi, _ := os.Stat(path); off != fi.Size() {
		t.Fatalf("整理完应记下位置，offset = %d", off)
	}

	// 没有新内容就不再调用
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatalf("没有新内容不应再调用，实际 %d 次", len(*prompts))
	}
}

func TestSummarizeKeepsSessionProjectOutsideGit(t *testing.T) {
	e := testEnv(t)
	root := paths.Clean(t.TempDir())
	sub := filepath.Join(root, "export", "review")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("补录订单")})
	if err != nil {
		t.Fatal(err)
	}
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"log":"试跑通过"}]}`, id), nil
	})
	now := e.st.Now()
	writeTranscript(t, s, "s1", root, now.Add(-10*time.Minute), "准备补录")
	writeTranscript(t, s, "s1", sub, now.Add(-9*time.Minute), "试跑一下", "claude:试跑通过")
	s.tick(context.Background())

	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "补录订单") {
		t.Fatalf("进了子目录也要带上会话所在项目的任务，否则会重复新建: %q", *prompts)
	}
	logs, err := e.st.SessionLogs("s1")
	if err != nil || !slices.ContainsFunc(logs, func(l store.Log) bool { return l.Text == "试跑通过" }) {
		t.Fatalf("进展应记到原来的任务上: %+v, %v", logs, err)
	}

	c := config.Config{Port: config.DefaultPort, Exclude: []string{root}}
	if err := c.Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, s, "s2", root, now.Add(-8*time.Minute), "隐藏后新开的会话")
	writeTranscript(t, s, "s2", sub, now.Add(-7*time.Minute), "再跑一次", "claude:跑完了")
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatal("会话所在项目隐藏后，子目录里的对话也不该整理")
	}
}

// 反馈原文是看页面的人写的，只进单独挂反馈的那次调用，那次的结果只能把列出的反馈挂到这段对话登记的任务上
func TestSummarizeLinksFeedbackInSeparateCall(t *testing.T) {
	e := testEnv(t)
	root := paths.Clean(t.TempDir())
	now := e.st.Now()
	e.st.Now = func() time.Time { return now.Add(-recentFeedback - time.Hour) }
	old, _ := e.st.AddMessage(store.Message{Body: "很久以前的需求：导出改成按月"})
	e.st.Now = func() time.Time { return now }
	mine, _ := e.st.AddMessage(store.Message{Body: "希望导出能\n按月分文件", Project: root})
	unsure, _ := e.st.AddMessage(store.Message{Body: "不确定项目的需求"})
	other, _ := e.st.AddMessage(store.Message{Body: "别的项目的需求", Project: "/w/other"})
	long, _ := e.st.AddMessage(store.Message{Body: strings.Repeat("长", feedbackClip+100), Project: root})
	elsewhere, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("别的会话的任务")})
	var task int64
	s, prompts := testSummarizer(t, e, func(p string) (string, error) {
		if !strings.Contains(p, "这段对话登记的任务") {
			return `{"ops":[{"action":"add","title":"导出按月分文件","status":"doing","log":"开始做"}]}`, nil
		}
		tasks, _ := e.st.Tasks(root)
		for _, tk := range tasks {
			if tk.Title == "导出按月分文件" {
				task = tk.ID
			}
		}
		return fmt.Sprintf(`{"links":[{"feedback":%d,"task":%d},{"feedback":%d,"task":%d},{"feedback":%d,"task":%d},{"feedback":%d,"task":%d}]}`,
			mine, task, other, task, old, task, unsure, elsewhere), nil
	})
	writeTranscript(t, s, "s1", root, now.Add(-10*time.Minute), "按反馈把导出改成按月分文件")
	s.tick(context.Background())

	if len(*prompts) != 2 {
		t.Fatalf("应调用两次模型，实际 %d 次", len(*prompts))
	}
	if strings.Contains((*prompts)[0], "希望导出能") || strings.Contains((*prompts)[0], "不确定项目的需求") {
		t.Fatalf("整理任务的那次不该看到反馈原文:\n%s", (*prompts)[0])
	}
	p := (*prompts)[1]
	if !strings.Contains(p, `"body": "希望导出能 按月分文件"`) || !strings.Contains(p, fmt.Sprintf(`"id": %d`, unsure)) || !strings.Contains(p, "导出按月分文件") {
		t.Fatalf("这个项目和没选项目的反馈、这段对话登记的任务都要列给模型:\n%s", p)
	}
	if strings.Contains(p, "别的项目的需求") || strings.Contains(p, "很久以前的需求") || strings.Contains(p, strings.Repeat("长", feedbackClip+1)) || strings.Contains(p, "别的会话的任务") {
		t.Fatalf("别的项目、太早的反馈和这段对话没登记的任务不该列，长反馈要截短:\n%s", p)
	}
	if m, _ := e.st.Message(mine); m.TaskID != task || m.Project != root {
		t.Fatalf("列给模型的反馈应挂到新任务上: %+v", m)
	}
	for _, id := range []int64{other, old, unsure, long} {
		if m, _ := e.st.Message(id); m.TaskID != 0 {
			t.Fatalf("没列给模型的反馈、这段对话没登记的任务都不能挂: %+v", m)
		}
	}
}

func TestSummarizeKeepsTasksWhenLinkingFeedbackFails(t *testing.T) {
	e := testEnv(t)
	root := paths.Clean(t.TempDir())
	e.st.AddMessage(store.Message{Body: "希望导出按月分文件", Project: root})
	s, prompts := testSummarizer(t, e, func(p string) (string, error) {
		if strings.Contains(p, "这段对话登记的任务") {
			return "", errors.New("timeout")
		}
		return `{"ops":[{"action":"add","title":"导出按月分文件","status":"doing","log":"开始做"}]}`, nil
	})
	path := writeTranscript(t, s, "s1", root, e.st.Now().Add(-10*time.Minute), "把导出改成按月分文件")
	s.tick(context.Background())
	s.tick(context.Background())

	if len(*prompts) != 2 {
		t.Fatalf("挂反馈失败不该让整段对话重新整理，实际调用 %d 次", len(*prompts))
	}
	off, _, _ := e.st.TranscriptOffset(path)
	if fi, _ := os.Stat(path); off != fi.Size() {
		t.Fatalf("任务已经写进去，位置应前进，offset = %d", off)
	}
}

func TestSummarizeWaitsForIdle(t *testing.T) {
	e := testEnv(t)
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	path := writeTranscript(t, s, "s1", t.TempDir(), e.st.Now().Add(-time.Minute), "在做")
	now := e.st.Now()
	os.Chtimes(path, now, now)
	s.tick(context.Background())
	if len(*prompts) != 0 {
		t.Fatal("会话还没闲下来，不应整理")
	}
}

func TestSummarizeNow(t *testing.T) {
	e := testEnv(t)
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	path := writeTranscript(t, s, "s1", t.TempDir(), e.st.Now().Add(-time.Minute), "开始做导出")
	now := e.st.Now()
	os.Chtimes(path, now, now)

	s.Now(filepath.Join(t.TempDir(), "x", "s2.jsonl"), 0, false)
	s.Now(path, 0, false)
	select {
	case <-s.kick:
	case <-time.After(5 * time.Second):
		t.Fatal("点名后应马上叫醒整理循环")
	}
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatalf("钩子点名的会话不等空闲，马上整理: %d", len(*prompts))
	}
	if len(s.now) != 0 {
		t.Errorf("projects 目录外的路径不理，点名用过就清掉: %v", s.now)
	}
	writeTranscript(t, s, "s1", t.TempDir(), e.st.Now(), "接着做")
	os.Chtimes(path, now, now)
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatal("点名只管一次，之后照常等空闲")
	}
}

func TestSummarizeSkipsOldSessions(t *testing.T) {
	e := testEnv(t)
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	path := writeTranscript(t, s, "old", t.TempDir(), e.st.Now().Add(-3*time.Hour), "开始自动整理之前的对话")
	s.tick(context.Background())
	if len(*prompts) != 0 {
		t.Fatal("开始自动整理之前开的会话，旧内容不应整理")
	}
	off, ok, _ := e.st.TranscriptOffset(path)
	if fi, _ := os.Stat(path); !ok || off != fi.Size() {
		t.Fatalf("应从文件末尾开始记，offset = %d", off)
	}
	// 之后新增的内容照常整理
	writeTranscript(t, s, "old", t.TempDir(), e.st.Now().Add(-5*time.Minute), "新的需求")
	s.tick(context.Background())
	if len(*prompts) != 1 || strings.Contains((*prompts)[0], "之前的对话") {
		t.Fatalf("只应整理新增的内容: %v", *prompts)
	}
}

func TestSummarizeRetriesOnError(t *testing.T) {
	e := testEnv(t)
	fail := true
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		if fail {
			return "", errors.New("claude: not logged in")
		}
		return `{"ops":[]}`, nil
	})
	path := writeTranscript(t, s, "s1", t.TempDir(), e.st.Now().Add(-5*time.Minute), "做点事")
	s.tick(context.Background())
	if off, _, _ := e.st.TranscriptOffset(path); off != 0 {
		t.Fatalf("失败时不应前进，offset = %d", off)
	}
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatal("失败后应隔一段时间再试")
	}
	fail = false
	base := e.st.Now()
	e.st.Now = func() time.Time { return base.Add(summarizeRetry + time.Minute) }
	s.tick(context.Background())
	if off, _, _ := e.st.TranscriptOffset(path); len(*prompts) != 2 || off == 0 {
		t.Fatalf("到时间应重试并前进: calls=%d offset=%d", len(*prompts), off)
	}
}

func TestSummarizeApplyGuards(t *testing.T) {
	e := testEnv(t)
	root, other := t.TempDir(), t.TempDir()
	doing, planned, push, auto := store.Doing, store.Planned, store.Push, true
	mine, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("标签系统改版"), Status: &doing})
	foreign, _ := e.st.AddTask(other, "s0", store.Patch{Title: ptrS("别的项目"), Status: &doing})
	held, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("等推送的"), Status: &doing, Stage: &push, AutoDone: &auto})
	blockedNote := "等运维开权限"
	blocked, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("导出到共享盘"), Status: &doing, WaitNote: &blockedNote})
	later, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("报表改版"), Status: &planned})
	bad, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("搜索提速"), Status: &doing})

	ops := fmt.Sprintf(`{"ops":[
{"action":"update","id":%d,"status":"doing","stage":"verify","progress":80,"wait_note":"等客户给测试账号","log":"标签规则改完",
 "checks":[{"kind":"review","result":"pass"},{"kind":"e2e","result":"fail","note":"兑换页超时"}]},
{"action":"update","id":%d,"status":"done","log":"不该改别的项目"},
{"action":"update","id":%d,"status":"done","stage":"commit","wait_note":"x","log":"不该改自动完成的状态和阶段"},
{"action":"update","id":%d,"stage":"commit","unblock":true,"log":"权限开好了"},
{"action":"update","id":%d,"stage":"verify","log":"计划中的不设阶段"},
{"action":"update","id":%d,"stage":"push","progress":50,"log":"程序阶段不归整理设"},
{"action":"add","title":"图片压缩","status":"scheduled","log":"先记下"},
{"action":"add","title":"旧报表","status":"cancelled","log":"用户说不做了"},
{"action":"add","title":"首页改版","status":"doing","stage":"commit","log":"改好待提交","checks":[{"kind":"review","result":"pass"}]}]}`,
		mine, foreign, held, blocked, later, bad)
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return ops, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "标签改版做完了，等我确认")
	s.tick(context.Background())

	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], `"stage": "push"`) || !strings.Contains((*prompts)[0], `"wait_note": "等运维开权限"`) {
		t.Fatalf("发给模型的任务里应有阶段和受阻: %v", *prompts)
	}
	if tk, _ := e.st.Task(mine); tk.Status != store.Doing || tk.Stage != store.Verify || tk.WaitNote != "等客户给测试账号" || tk.Progress != 80 || tk.LastSession != "s1" {
		t.Fatalf("进行中的任务应改阶段、记受阻: %+v", tk)
	}
	cs, _ := e.st.Checks()
	if c := cs[mine]; len(c) != 2 || c[0].Kind != store.CheckReview || c[0].Result != store.CheckPass ||
		c[1].Kind != store.CheckE2E || c[1].Result != store.CheckFail || c[1].Note != "兑换页超时" {
		t.Fatalf("检查结果应记下: %+v", c)
	}
	if tk, _ := e.st.Task(foreign); tk.Status != store.Doing {
		t.Fatalf("不应改别的项目的任务: %+v", tk)
	}
	if tk, _ := e.st.Task(held); tk.Status != store.Doing || tk.Stage != store.Push || !tk.AutoDone || tk.WaitNote != "" {
		t.Fatalf("自动完成的任务状态和阶段归程序管: %+v", tk)
	}
	if tk, _ := e.st.Task(blocked); tk.WaitNote != "" || tk.WaitTask != 0 || tk.Stage != store.Commit {
		t.Fatalf("unblock 应解除受阻: %+v", tk)
	}
	if tk, _ := e.st.Task(later); tk.Status != store.Planned || tk.Stage != store.Dev {
		t.Fatalf("不是进行中的不设阶段: %+v", tk)
	}
	if tk, _ := e.st.Task(bad); tk.Stage != store.Dev || tk.Progress != 0 {
		t.Fatalf("不认识的阶段整条跳过: %+v", tk)
	}
	tasks, _ := e.st.Tasks(root)
	got := map[string]store.Task{}
	for _, tk := range tasks {
		got[tk.Title] = tk
	}
	if got["图片压缩"].Status != store.Planned {
		t.Fatalf("已排期没给日期时记成未排期: %+v", got["图片压缩"])
	}
	if got["旧报表"].Status != store.Cancelled {
		t.Fatalf("取消没给原因时用 log 当原因: %+v", got["旧报表"])
	}
	if tk := got["首页改版"]; tk.Status != store.Doing || tk.Stage != store.Commit || len(cs[tk.ID]) != 1 {
		t.Fatalf("新建的任务也要带上阶段和检查: %+v %+v", tk, cs[tk.ID])
	}
}

func TestSummarizeFollowsOnlyDoneTaskOfProject(t *testing.T) {
	e := testEnv(t)
	root, other := t.TempDir(), t.TempDir()
	done, doing := store.Done, store.Doing
	shipped, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("出库一页办完"), Status: &done})
	unfinished, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("还在做的"), Status: &doing})
	foreign, _ := e.st.AddTask(other, "s1", store.Patch{Title: ptrS("别的项目做完的"), Status: &done})
	justDone, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("这段对话里刚做完的"), Status: &doing})
	auto := true
	pushing, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("等推送的"), Status: &doing, AutoDone: &auto})

	ops := fmt.Sprintf(`{"ops":[
{"action":"add","title":"发货邮件可关","status":"doing","follows":%d,"log":"上线后追加"},
{"action":"add","title":"接着没做完的","status":"doing","follows":%d,"log":"x"},
{"action":"add","title":"接着别的项目的","status":"doing","follows":%d,"log":"y"},
{"action":"update","id":%d,"status":"done","log":"做完了"},
{"action":"add","title":"接着刚做完的","status":"doing","follows":%d,"log":"z"},
{"action":"add","title":"接着等推送的","status":"doing","follows":%d,"log":"w"}]}`, shipped, unfinished, foreign, justDone, justDone, pushing)
	s, _ := testSummarizer(t, e, func(string) (string, error) { return ops, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "部署了以后改单会发邮件吗")
	s.tick(context.Background())

	tasks, _ := e.st.Tasks(root)
	got := map[string]store.Task{}
	for _, tk := range tasks {
		got[tk.Title] = tk
	}
	if got["发货邮件可关"].Follows != shipped {
		t.Errorf("完成后另建的记下接着哪条: %+v", got["发货邮件可关"])
	}
	if got["接着没做完的"].ID == 0 || got["接着没做完的"].Follows != 0 {
		t.Errorf("没完成的那条应接着记，不记成后续: %+v", got["接着没做完的"])
	}
	if got["接着别的项目的"].ID == 0 || got["接着别的项目的"].Follows != 0 {
		t.Errorf("只认这个项目给模型看过的任务: %+v", got["接着别的项目的"])
	}
	if got["接着刚做完的"].Follows != justDone {
		t.Errorf("同一批里前面的 op 刚标完成的也能接着: %+v", got["接着刚做完的"])
	}
	if got["接着等推送的"].Follows != pushing {
		t.Errorf("等推送、上线后自动完成的算做完了: %+v", got["接着等推送的"])
	}
}

func TestSummarizeRefiningJustFinishedWorkKeepsTaskDoneAndMovesDoneTime(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	done := store.Done
	earlier := e.st.Now().Add(-time.Hour).Unix()
	mine, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("官网设计"), Status: &done, At: earlier})
	other, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("别的会话做完的"), Status: &done, At: earlier})

	ops := fmt.Sprintf(`{"ops":[
{"action":"update","id":%d,"status":"done","log":"首页改排版"},
{"action":"update","id":%d,"status":"done","log":"顺手改了一处"}]}`, mine, other)
	s, _ := testSummarizer(t, e, func(string) (string, error) { return ops, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "首页排版再紧凑点")
	s.tick(context.Background())

	if tk, _ := e.st.Task(mine); tk.Status != store.Done || tk.DoneAt <= earlier {
		t.Errorf("这个会话里完成后接着改，应保持完成、完成时间挪到这次: %+v", tk)
	}
	if tk, _ := e.st.Task(other); tk.Status != store.Done || tk.DoneAt != earlier {
		t.Errorf("别的会话完成的任务，完成时间不该变: %+v", tk)
	}
}

func TestSummarizeRefiningDeployedTaskNeitherReopensNorMovesDoneTimeBack(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	sha := gitRun(t, root, "rev-parse", "HEAD")
	gitRun(t, root, "push", "-q", "origin", "main")
	if err := saveWorkers(e.dataDir, map[string]string{"acme/site": "tag1"}); err != nil {
		t.Fatal(err)
	}
	// 构建完成写的完成时间晚于这段对话的最后一条记录
	built := e.st.Now().Add(-time.Minute).Unix()
	done := store.Done
	id, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("官网设计"), Status: &done, Commits: []string{sha}, At: built})

	ops := fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"done","log":"首页改排版"}]}`, id)
	s, _ := testSummarizer(t, e, func(string) (string, error) { return ops, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "首页排版再紧凑点")
	s.tick(context.Background())

	if tk, _ := e.st.Task(id); tk.Status != store.Done || tk.AutoDone || tk.DoneAt != built {
		t.Errorf("提交早已上线，接着改不该改回待部署，完成时间也不该往回挪: %+v", tk)
	}
}

func TestSummarizeSkipsExcludedKeepsClaudeReport(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	c := config.Config{Port: config.DefaultPort, Exclude: []string{root}}
	if err := c.Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "隐藏的项目")
	writeTranscript(t, s, "s2", t.TempDir(), e.st.Now().Add(-5*time.Minute), "claude:已经改好，正式站显示对了")
	s.tick(context.Background())
	if len(*prompts) != 1 || strings.Contains((*prompts)[0], "隐藏的项目") || !strings.Contains((*prompts)[0], "已经改好，正式站显示对了") {
		t.Fatalf("隐藏的项目不整理；只有 Claude 汇报结果的也要整理: %v", *prompts)
	}
}

// 在别的项目里整理时，也不能带上隐藏项目的纠正记录和提交、不公开任务的纠正记录；它们再多也不占名额
func TestSummarizeLeavesOutHidden(t *testing.T) {
	e := testEnv(t)
	root, hidden := t.TempDir(), gitRepo(t)
	gitRun(t, hidden, "commit", "-q", "--allow-empty", "-m", "fix: 隐藏项目的提交")
	doing, planned := store.Doing, store.Planned
	correct := func(project, note string, private bool) {
		id, err := e.st.AddTask(project, "s0", store.Patch{Title: ptrS("任务"), Status: &doing, Private: &private, By: store.ByAuto})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.st.UpdateTask(id, "s0", store.Patch{Status: &planned, Log: note, By: store.ByManual}); err != nil {
			t.Fatal(err)
		}
	}
	correct(root, "公开的说明", false)
	for range correctionExamples {
		correct(hidden, "隐藏的说明", false)
		correct(root, "不公开的说明", true)
	}
	chunk := transcript.Chunk{Items: []transcript.Item{{Kind: transcript.Edit, At: e.st.Now(), Text: filepath.Join(hidden, "a.txt")}}}
	if cs := recentCommits(config.Config{}, chunk, root); !slices.ContainsFunc(cs, func(c commit) bool { return c.Subject == "fix: 隐藏项目的提交" }) {
		t.Fatalf("没隐藏时应带上改过文件的其他仓库的提交: %+v", cs)
	}

	cfg := config.Config{Exclude: []string{paths.Clean(hidden)}}
	if cs := recentCommits(cfg, chunk, root); len(cs) != 0 {
		t.Errorf("不应带上隐藏项目的提交: %+v", cs)
	}
	cfg.Exclude = append(cfg.Exclude, hidden)
	s, _ := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	var b strings.Builder
	if err := s.writeCorrections(&b, cfg); err != nil {
		t.Fatal(err)
	}
	if got := b.String(); strings.Contains(got, "隐藏的说明") || strings.Contains(got, "不公开的说明") || !strings.Contains(got, "：公开的说明") {
		t.Errorf("只应带上没隐藏的项目里公开任务的纠正:\n%s", got)
	}
}

func TestSummarySchemaIsJSON(t *testing.T) {
	var v map[string]any
	if err := json.Unmarshal([]byte(summarySchema), &v); err != nil {
		t.Fatal(err)
	}
}

func TestCorrectionsFeedBack(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing, verify, planned := store.Doing, store.Verify, store.Planned
	note := "等设计定稿"
	id, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("导出格式"), Status: &doing, Stage: &verify, WaitNote: &note, By: store.ByAuto})

	// 命令行改后台整理的结果，记成一条纠正；改自己手动记的不算
	if err := e.st.UpdateTask(id, "s1", store.Patch{Status: &planned, Log: "先放一放", By: store.ByManual}); err != nil {
		t.Fatal(err)
	}
	e.st.UpdateTask(id, "s1", store.Patch{Title: ptrS("导出格式（CSV）"), By: store.ByManual})
	cs, err := e.st.Corrections(10)
	if err != nil || len(cs) != 1 {
		t.Fatalf("corrections = %+v, %v", cs, err)
	}
	if c := cs[0]; !strings.Contains(c.Before, "doing·verify（受阻：等设计定稿）") || !strings.Contains(c.After, "planned") || c.Note != "先放一放" {
		t.Fatalf("correction = %+v", c)
	}

	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	writeTranscript(t, s, "s2", root, e.st.Now().Add(-5*time.Minute), "这个也以后再说")
	s.tick(context.Background())
	if len(*prompts) == 0 || !strings.Contains((*prompts)[0], "用户以前改过的整理结果") || !strings.Contains((*prompts)[0], "先放一放") {
		t.Fatalf("整理时应带上用户的纠正: %v", *prompts)
	}
}

func TestDailyReview(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing, planned := store.Doing, store.Planned
	a, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("标签系统"), Status: &doing})
	e.st.AddTask(root, "s0", store.Patch{Title: ptrS("图片压缩"), Status: &planned})
	e.st.RecordReply("s0", root, "标签系统已经做完并提交")

	ops := fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"done","log":"回复里说已经做完"},{"action":"add","title":"不该新建","log":"x"}]}`, a)
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return ops, nil })
	delete(s.retry, metaReview)
	morning := time.Date(2026, 12, 3, config.DefaultReviewHour, 5, 0, 0, time.Local)
	e.st.Now = func() time.Time { return morning.Add(-time.Hour) }
	s.tick(context.Background())
	if len(*prompts) != 0 {
		t.Fatal("还没到钟点，不应复查")
	}
	e.st.Now = func() time.Time { return morning }
	s.tick(context.Background())
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "标签系统已经做完并提交") {
		t.Fatalf("应复查一次并带上最近的回复: %v", *prompts)
	}
	if tk, _ := e.st.Task(a); tk.Status != store.Done {
		t.Fatalf("复查应能改正状态: %+v", tk)
	}
	if tasks, _ := e.st.Tasks(root); len(tasks) != 2 {
		t.Fatalf("复查不应新建任务: %d 条", len(tasks))
	}
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatal("一天只复查一次")
	}
}

func TestSummarizeSource(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing := store.Doing
	filled, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("标签系统改版"), Status: &doing, Source: ptrS("客服反馈 · 鈴木")})
	ops := fmt.Sprintf(`{"ops":[
{"action":"add","title":"相册支持按地点分组","status":"doing","source":"客户反馈 · 山田","log":"分组规则写好了"},
{"action":"update","id":%d,"source":"客户反馈","log":"标签规则改完"}]}`, filled)
	s, _ := testSummarizer(t, e, func(string) (string, error) { return ops, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "山田想按地点看相册")
	s.tick(context.Background())

	tasks, _ := e.st.Tasks(root)
	for _, tk := range tasks {
		switch tk.Title {
		case "相册支持按地点分组":
			if tk.Source != "客户反馈 · 山田" {
				t.Errorf("新建的任务应记下来源: %+v", tk)
			}
		case "标签系统改版":
			if tk.Source != "客服反馈 · 鈴木" {
				t.Errorf("已有的来源不应被改: %+v", tk)
			}
		}
	}
}

func TestSummarizeUsesRenames(t *testing.T) {
	e := testEnv(t)
	cfg, _ := config.Load(e.dataDir)
	cfg.Rename("山田", "山田さん")
	if err := cfg.Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return `{"ops":[{"action":"add","title":"相册支持按地点分组","status":"doing","source":"山田","log":"分组规则写好了"}]}`, nil
	})
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "山田想按地点看相册")
	s.tick(context.Background())
	if tasks, _ := e.st.Tasks(root); len(tasks) != 1 || tasks[0].Source != "山田さん" {
		t.Errorf("记成旧名的应换成设置里改过的名字: %+v", tasks)
	}
}

func TestSummarizeSkipsDroppedSource(t *testing.T) {
	e := testEnv(t)
	cfg, _ := config.Load(e.dataDir)
	cfg.Drop("山田")
	if err := cfg.Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return `{"ops":[{"action":"add","title":"相册支持按地点分组","status":"doing","source":"山田","log":"分组规则写好了"}]}`, nil
	})
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "山田想按地点看相册")
	s.tick(context.Background())
	if tasks, _ := e.st.Tasks(root); len(tasks) != 1 || tasks[0].Source != "" {
		t.Errorf("设置里删掉的来源不应再记: %+v", tasks)
	}
}

// closeEnv 建一个项目：会话 s1 做着两件事，最后一轮回复说其中一件做完了
func closeEnv(t *testing.T) (*env, string, int64, int64) {
	t.Helper()
	e := testEnv(t)
	root := t.TempDir()
	doing := store.Doing
	a, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("相册支持按地点分组"), Status: &doing})
	b, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("夜间模式"), Status: &doing})
	e.st.RecordReply("s1", root, "按地点分组已经上线，试了三个相册都对；夜间模式刚开了个头，下次接着做")
	e.st.RegisterProc(4242, "Tue Dec 1 10:00:00 2026", "s1", root)
	return e, root, a, b
}

func closeReply(a int64) func(string) (string, error) {
	return func(prompt string) (string, error) {
		if !strings.Contains(prompt, "这个会话里登记、更新过、还没完成的任务") {
			return `{"ops":[]}`, nil
		}
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"done","log":"按地点分组已上线"},{"action":"update","id":999,"status":"done"}]}`, a), nil
	}
}

func TestCloseOnSessionEnd(t *testing.T) {
	e, root, a, b := closeEnv(t)
	s, prompts := testSummarizer(t, e, closeReply(a))
	path := writeTranscript(t, s, "s1", root, e.st.Now().Add(-time.Minute), "做按地点分组")
	os.Chtimes(path, e.st.Now(), e.st.Now()) // 刚说完就关，还没闲下来
	s.now[path] = true
	s.alive = func(proc.Info) bool { return false }
	e.st.QueueClose("s1")
	s.tick(context.Background())
	if len(*prompts) != 2 || !strings.Contains((*prompts)[1], "下次接着做") {
		t.Fatalf("先整理剩下的对话，再拿最后的回复收尾: %d 次 %v", len(*prompts), *prompts)
	}
	if tk, _ := e.st.Task(a); tk.Status != store.Done {
		t.Errorf("回复说做完的标完成: %+v", tk)
	}
	if tk, _ := e.st.Task(b); tk.Status != store.Doing {
		t.Errorf("没做完的保持原样: %+v", tk)
	}
	if ps, _ := e.st.Procs(); len(ps) != 0 {
		t.Errorf("收尾后不再看这个会话的进程: %+v", ps)
	}
	s.tick(context.Background())
	if len(*prompts) != 2 {
		t.Errorf("只收尾一次: %d", len(*prompts))
	}
}

func TestCloseDeadSession(t *testing.T) {
	e, root, a, _ := closeEnv(t)
	s, prompts := testSummarizer(t, e, closeReply(a))
	s.tick(context.Background())
	if len(*prompts) != 0 {
		t.Fatalf("进程还在的会话不收尾: %v", *prompts)
	}
	s.alive = func(proc.Info) bool { return false }
	path := writeTranscript(t, s, "s1", root, e.st.Now(), "关窗口前最后一句")
	os.Chtimes(path, e.st.Now(), e.st.Now()) // 刚写完，还没闲下来
	s.tick(context.Background())
	if len(*prompts) != 0 {
		t.Fatalf("进程没了但对话还没整理完，先等: %v", *prompts)
	}
	old := e.st.Now().Add(-time.Hour)
	os.Chtimes(path, old, old)
	s.tick(context.Background())
	if len(*prompts) != 2 || !strings.Contains((*prompts)[1], "下次接着做") {
		t.Fatalf("对话整理完再拿最后的回复收尾: %d 次", len(*prompts))
	}
	if tk, _ := e.st.Task(a); tk.Status != store.Done {
		t.Errorf("直接关窗口的会话也收尾: %+v", tk)
	}
}

func TestTaskViewsCarryChecks(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing := store.Doing
	id, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("拖动排序"), Status: &doing})
	e.st.SetCheck(store.Check{TaskID: id, Kind: store.CheckReview, Result: store.CheckFail, Note: "拖到最后一格会弹回"})
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "两处问题都修好了")
	s.tick(context.Background())
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], `"result": "fail"`) || !strings.Contains((*prompts)[0], "拖到最后一格会弹回") {
		t.Fatalf("整理时应让模型看到任务已有的检查结果: %v", *prompts)
	}
}

// 用命令行改文件、提交的仓库没有编辑记录，只能按 git 命令运行的时间认
func TestRecentCommitsFromGitCommand(t *testing.T) {
	dir := paths.Clean(t.TempDir())
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	repo := func(name string, at time.Time) string {
		r := filepath.Join(dir, name)
		gitRun(t, dir, "init", "-q", "-b", "main", r)
		t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("%d +0000", at.Unix()))
		gitRun(t, r, "commit", "-q", "--allow-empty", "-m", name)
		return r
	}
	root := repo("core", start.Add(-24*time.Hour))
	repo("site-a", start.Add(5*time.Second))
	repo("other-session", start.Add(5*time.Minute))
	hidden := repo("hidden", start.Add(5*time.Second))
	chunk := transcript.Chunk{Items: []transcript.Item{{Kind: transcript.Claude, At: start.Add(30 * time.Second), Text: "提交好了"}},
		Runs: []transcript.Run{{ID: "t1", At: start.Add(300 * time.Millisecond), End: start.Add(20 * time.Second)}}}
	cs := recentCommits(config.Config{Exclude: []string{hidden}}, chunk, root)
	if len(cs) != 1 || cs[0].Subject != "site-a" || cs[0].Root != filepath.Join(dir, "site-a") {
		t.Fatalf("只带上命令运行期间有新提交、没隐藏的仓库: %+v", cs)
	}
	chunk.Runs[0].End = time.Time{}
	if cs := recentCommits(config.Config{}, chunk, root); len(cs) != 0 {
		t.Fatalf("命令还没有结果，分不清之后的提交是谁做的，先不算: %+v", cs)
	}
	chunk.Runs[0].At = start.Add(-48 * time.Hour)
	if cs := recentCommits(config.Config{}, chunk, root); len(cs) != 0 {
		t.Fatalf("一直没有结果的旧命令不该把更早的提交带进来: %+v", cs)
	}
	chunk.Runs = nil
	if cs := recentCommits(config.Config{}, chunk, root); len(cs) != 0 {
		t.Fatalf("没有 git 命令时不看旁边的仓库: %+v", cs)
	}
}

// 用户发话 15 秒后就整理，这时 git 命令可能还没跑完：提交要等读到结果后的那段再列给模型
func TestSummarizeCommitsOfUnfinishedCommand(t *testing.T) {
	e := testEnv(t)
	dir := paths.Clean(t.TempDir())
	root, site := filepath.Join(dir, "core"), filepath.Join(dir, "site-b")
	gitRun(t, dir, "init", "-q", "-b", "main", root)
	gitRun(t, dir, "init", "-q", "-b", "main", site)
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	start := e.st.Now().Add(-20 * time.Minute).Truncate(time.Second)
	path := writeTranscript(t, s, "s1", root, start, "把几个站都提交了")
	read := func(line string) {
		t.Helper()
		if line != "" {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			f.WriteString(line + "\n")
			f.Close()
		}
		if err := s.file(context.Background(), config.Config{}, path, time.Now().Add(time.Hour), false); err != nil {
			t.Fatal(err)
		}
	}
	at := func(d time.Duration) string { return start.Add(d).UTC().Format(time.RFC3339) }
	read(fmt.Sprintf(`{"type":"assistant","sessionId":"s1","cwd":%q,"timestamp":%q,"message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"cd ../site-b; git commit -m x"}}]}}`, root, at(time.Second)))
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("%d +0000", start.Add(30*time.Second).Unix()))
	gitRun(t, site, "commit", "-q", "--allow-empty", "-m", "feat: 命令跑完才有的提交")
	// 页面服务重启后接着整理
	s2, _ := testSummarizer(t, e, nil)
	s2.dir, s2.run = s.dir, s.run
	s = s2
	read(fmt.Sprintf(`{"type":"user","sessionId":"s1","cwd":%q,"timestamp":%q,"message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`, root, at(time.Minute)))
	writeTranscript(t, s, "s1", root, start.Add(2*time.Minute), "claude:都提交好了")
	// 整理失败后的重试期里会话关掉，这段要等重试时再读
	s.retry[path] = time.Now().Add(2 * time.Hour)
	s.now[path] = true
	e.st.QueueClose("s1")
	read("")
	delete(s.retry, path)
	read("")
	if len(*prompts) != 2 || strings.Contains((*prompts)[0], "命令跑完才有的提交") || !strings.Contains((*prompts)[1], "命令跑完才有的提交") {
		t.Fatalf("应在读到结果后的那段列出提交: %q", *prompts)
	}
}

// 旁边的仓库可能是别人打包来的，.git/config 里能指定检查签名、补取对象时运行的程序
func TestGitIgnoresProgramsInRepoConfig(t *testing.T) {
	dir := t.TempDir()
	ran, prog, repo := filepath.Join(dir, "ran"), filepath.Join(dir, "prog"), filepath.Join(dir, "repo")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\ntouch "+ran+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "init", "-q", "-b", "main", repo)
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "a")
	raw := filepath.Join(dir, "commit")
	at := time.Now().Unix()
	os.WriteFile(raw, fmt.Appendf(nil, "tree %s\nauthor t <t@e> %d +0000\ncommitter t <t@e> %d +0000\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n x\n -----END PGP SIGNATURE-----\n\nsigned\n",
		gitRun(t, repo, "rev-parse", "HEAD^{tree}"), at, at), 0o600)
	gitRun(t, repo, "reset", "-q", "--hard", gitRun(t, repo, "hash-object", "-t", "commit", "-w", raw))
	for k, v := range map[string]string{"log.showSignature": "true", "gpg.program": prog, "core.sshCommand": prog, "remote.origin.url": "ssh://x/y",
		"remote.origin.promisor": "true", "core.repositoryformatversion": "1", "extensions.partialclone": "origin"} {
		gitRun(t, repo, "config", k, v)
	}
	if cs := gitCommits(repo, time.Now().Add(-time.Hour), 0); len(cs) != 1 || cs[0].Subject != "signed" {
		t.Fatalf("提交照常列出: %+v", cs)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("列提交时运行了仓库配置里的程序")
	}
	activity.Pushed(repo, strings.Repeat("1", 40))
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("查本地没有的提交时运行了仓库配置里的程序")
	}
}

func TestReviewSeesLastRepliesOfStalledTask(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing := store.Doing
	now := time.Date(2026, 12, 22, config.DefaultReviewHour, 5, 0, 0, time.Local)
	e.st.Now = func() time.Time { return now.Add(-14 * 24 * time.Hour) }
	id, _ := e.st.AddTask(root, "old", store.Patch{Title: ptrS("补录快递单号"), Status: &doing})
	e.st.RecordReply("old", root, "导入文件已备好，等你在后台导入")
	e.st.Now = func() time.Time { return now }

	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"todo":"在后台导入快递单号","log":""}]}`, id), nil
	})
	delete(s.retry, metaReview)
	s.tick(context.Background())
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "导入文件已备好，等你在后台导入") {
		t.Fatalf("停了两周的任务，复查时应带上它所在会话的最后回复: %v", *prompts)
	}
	if tk, _ := e.st.Task(id); tk.Todo != "在后台导入快递单号" || tk.Status != store.Doing {
		t.Fatalf("应记下待办: %+v", tk)
	}
}

func TestTodoClearedWhenDoneByUserOrTaskFinished(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing, done := store.Doing, store.Done
	id, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("上线核对"), Status: &doing, Todo: ptrS("部署后台服务")})
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"todo_done":true,"log":"后台已部署"}]}`, id), nil
	})
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "部署好了")
	s.tick(context.Background())
	if tk, _ := e.st.Task(id); tk.Todo != "" || tk.Status != store.Doing {
		t.Fatalf("做完了应清掉待办: %+v", tk)
	}
	if err := e.st.UpdateTask(id, "", store.Patch{Todo: ptrS("转告同事")}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateTask(id, "", store.Patch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	if tk, _ := e.st.Task(id); tk.Todo != "" {
		t.Fatalf("任务完成时应清掉待办: %+v", tk)
	}
}

func TestReviewKeepsPrivateTasksOutOfPublicPrompt(t *testing.T) {
	e := testEnv(t)
	root, other := t.TempDir(), t.TempDir()
	doing, done, private := store.Doing, store.Done, true
	now := time.Date(2026, 12, 22, config.DefaultReviewHour, 5, 0, 0, time.Local)
	e.st.Now = func() time.Time { return now }
	public, _ := e.st.AddTask(root, "open", store.Patch{Title: ptrS("公开的页面"), Status: &doing})
	e.st.UpdateTask(public, "mixed", store.Patch{Log: "接着做"})
	e.st.UpdateTask(public, "elsewhere", store.Patch{Log: "再接着做"})
	hidden, _ := e.st.AddTask(root, "mixed", store.Patch{Title: ptrS("保密的合同"), Status: &doing, Private: &private})
	e.st.AddTask(other, "elsewhere", store.Patch{Title: ptrS("保密的旧事"), Status: &done, Private: &private})
	e.st.RecordReply("open", root, "页面做到一半")
	e.st.RecordReply("mixed", root, "保密的合同谈到一半")
	e.st.RecordReply("elsewhere", other, "保密的旧事办完了")

	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"progress":50,"log":""},{"action":"update","id":%d,"progress":60,"log":""}]}`, public, hidden), nil
	})
	delete(s.retry, metaReview)
	s.tick(context.Background())
	if len(*prompts) != 2 {
		t.Fatalf("公开的和不公开的应分两次复查，实际 %d 次", len(*prompts))
	}
	if p := (*prompts)[0]; !strings.Contains(p, "页面做到一半") || strings.Contains(p, "保密") {
		t.Fatalf("复查公开任务时不能带上不公开任务和做过它的会话: %s", p)
	}
	if p := (*prompts)[1]; !strings.Contains(p, "保密的合同谈到一半") || strings.Contains(p, "公开的页面") {
		t.Fatalf("不公开的任务应单独复查: %s", p)
	}
	a, _ := e.st.Task(public)
	b, _ := e.st.Task(hidden)
	if a.Progress != 50 || b.Progress != 60 {
		t.Fatalf("两次复查应各改各的任务: %d %d", a.Progress, b.Progress)
	}
}

func TestTaskStaysOwnedBySessionAfterAnotherSessionUpdatesIt(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	done := store.Done
	id, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("设置可订品牌"), Status: &done, At: e.st.Now().Add(-time.Hour).Unix()})
	e.st.UpdateTask(id, "deploy", store.Patch{Log: "已部署"})
	before, _ := e.st.Task(id)
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"done","log":"折扣率核对无误"}]}`, id), nil
	})
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-5*time.Minute), "折扣率准确吗", "claude:准确")
	s.tick(context.Background())
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], `"this_session": true`) {
		t.Fatalf("别的会话更新过以后，仍应算这个会话做过的任务: %v", *prompts)
	}
	if after, _ := e.st.Task(id); after.DoneAt <= before.DoneAt {
		t.Fatalf("接着做的，完成时间应挪到这次: %d -> %d", before.DoneAt, after.DoneAt)
	}
}
