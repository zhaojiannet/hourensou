package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func appendLine(t *testing.T, path string, v map[string]any) {
	t.Helper()
	b, _ := json.Marshal(v)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

func said(session, cwd, text string, at time.Time) map[string]any {
	return map[string]any{"type": "user", "sessionId": session, "cwd": cwd, "entrypoint": "cli",
		"timestamp": at.UTC().Format(time.RFC3339), "message": map[string]any{"content": text}}
}

func TestMessagesQueuedWhileClaudeWorksAreSummarized(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	s, prompts := testSummarizer(t, e, noOps)
	at := e.st.Now().Add(-time.Minute)
	path := writeTranscript(t, s, "s1", root, at, "改导入", "claude:在改")
	for kind, text := range map[string]string{"human": "顺便把导出也改了", "peer": "别的会话说接口好了", "task-notification": "后台任务跑完"} {
		mode := "prompt"
		if kind == "task-notification" {
			mode = kind
		}
		appendLine(t, path, map[string]any{"type": "attachment", "sessionId": "s1", "cwd": root, "entrypoint": "cli",
			"timestamp":  at.UTC().Format(time.RFC3339),
			"attachment": map[string]any{"type": "queued_command", "prompt": text, "commandMode": mode, "origin": map[string]any{"kind": kind}}})
	}
	s.now[path] = true
	s.tick(context.Background())
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "顺便把导出也改了") || !strings.Contains((*prompts)[0], "别的会话说接口好了") {
		t.Fatalf("干活途中收到的消息没交给模型: %v", *prompts)
	}
	if strings.Contains((*prompts)[0], "后台任务跑完") {
		t.Fatal("后台任务的通知不该算成用户的话")
	}
}

func TestChunkAcrossProjects(t *testing.T) {
	e := testEnv(t)
	a, b, hidden := gitRepo(t), gitRepo(t), gitRepo(t)
	id, _ := e.st.AddTask(a, "s1", store.Patch{Title: ptrS("在 A 登记的"), Status: ptrSt(store.Doing)})
	other, _ := e.st.AddTask(a, "s9", store.Patch{Title: ptrS("别人在 A 登记的"), Status: ptrSt(store.Doing)})
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"log":"在 B 里接着做"},{"action":"update","id":%d,"log":"不该写"}]}`, id, other), nil
	})
	if err := (config.Config{Exclude: []string{hidden}}).Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.dir, "p", "s1.jsonl")
	os.MkdirAll(filepath.Dir(path), 0o700)
	at := e.st.Now().Add(-time.Minute)
	appendLine(t, path, said("s1", b, "在 B 说的", at))
	appendLine(t, path, said("s1", hidden, "在隐藏项目说的", at))
	s.now[path] = true
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatalf("末尾停在隐藏的项目时，前面的内容仍要整理: 调用 %d 次", len(*prompts))
	}
	p := (*prompts)[0]
	if strings.Contains(p, "在隐藏项目说的") || !strings.Contains(p, "在 B 说的") || !strings.Contains(p, "在 A 登记的") || strings.Contains(p, "别人在 A 登记的") {
		t.Fatalf("提示不对: %s", p)
	}
	if ls, _ := e.st.Logs(id); ls[len(ls)-1].Text != "在 B 里接着做" {
		t.Fatalf("这个会话在别的项目登记的任务应能接着记: %+v", ls)
	}
	if ls, _ := e.st.Logs(other); ls[len(ls)-1].Text == "不该写" {
		t.Fatal("别的会话、别的项目的任务不能改")
	}
}

func TestWorktreeCommitsAreListed(t *testing.T) {
	root := gitRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitRun(t, root, "worktree", "add", "-q", "-b", "feature", wt)
	os.WriteFile(filepath.Join(wt, "x"), []byte("1"), 0o600)
	gitRun(t, wt, "add", "x")
	gitRun(t, wt, "commit", "-q", "-m", "附加工作目录里的提交")
	e := testEnv(t)
	s, prompts := testSummarizer(t, e, noOps)
	s.now[writeTranscript(t, s, "s1", wt, time.Now().Add(-time.Minute), "提交", "claude:提交了")] = true
	s.tick(context.Background())
	if len(*prompts) != 1 || !strings.Contains((*prompts)[0], "附加工作目录里的提交") {
		t.Fatalf("附加工作目录里的提交要列给模型: %v", *prompts)
	}
}
