package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestRateLevelBelongsToOneCompletion(t *testing.T) {
	e := testEnv(t)
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	e.st.Now = func() time.Time { return base }
	done, doing := store.Done, store.Doing
	id, err := e.st.AddTask("/p", "s1", store.Patch{Title: ptrS("加导出按钮"), Status: &doing, Log: "接口写完了"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.UpdateTask(id, "s1", store.Patch{Status: &done, Log: "页面上也能导出了"}); err != nil {
		t.Fatal(err)
	}
	var got []rateFacts
	r := &rater{e: e, dir: t.TempDir(), countLines: func() error { return nil },
		run: func(_ context.Context, _, _, prompt, _ string) ([]byte, error) {
			if err := json.Unmarshal([]byte(prompt), &got); err != nil {
				t.Fatalf("prompt: %v", err)
			}
			return []byte(`{"items":[{"id":0,"level":3}]}`), nil
		}}
	if err := r.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "加导出按钮" || len(got[0].Logs) != 2 || got[0].Days != 1 {
		t.Fatalf("交给模型的任务: %+v", got)
	}
	if w, _ := e.st.Workloads(); w[id].Level != 3 {
		t.Fatalf("定级后应存下 3 级: %+v", w[id])
	}
	if todo, _ := e.st.Unrated(); len(todo) != 0 {
		t.Fatalf("定过级的不再定: %+v", todo)
	}

	e.st.Now = func() time.Time { return base.Add(24 * time.Hour) }
	if err := e.st.UpdateTask(id, "s1", store.Patch{Status: &doing, Log: "还要支持 CSV"}); err != nil {
		t.Fatal(err)
	}
	if w, _ := e.st.Workloads(); w[id].Level != 0 {
		t.Fatalf("重新打开的任务不显示旧级别: %+v", w[id])
	}
	e.st.Now = func() time.Time { return base.Add(25 * time.Hour) }
	if err := e.st.UpdateTask(id, "s1", store.Patch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	if todo, _ := e.st.Unrated(); len(todo) != 1 {
		t.Fatalf("再次完成后要重新定级，因为活变多了: %+v", todo)
	}
}

// 会话里的时长和提问归给紧接着写进展的任务：A 在 10:10 写进展，B 在 10:30 写，
// 10:00–10:10 的 10 分钟和 10:00 的提问算 A，10:10–10:30 里隔不超过 15 分钟的 20 分钟和 10:20 的提问算 B。
func TestSessionWorkGoesToNextLoggedTask(t *testing.T) {
	e := testEnv(t)
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	at := func(min int) time.Time { return base.Add(time.Duration(min) * time.Minute) }
	add := func(title string, min int) int64 {
		e.st.Now = func() time.Time { return at(min) }
		id, err := e.st.AddTask("/p", "s1", store.Patch{Title: ptrS(title), Log: title + "做完了"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := add("A", 10), add("B", 30)

	dir := t.TempDir()
	var sb strings.Builder
	line := func(kind string, min int, text string) {
		ts := at(min).UTC().Format(time.RFC3339)
		if kind == "user" {
			fmt.Fprintf(&sb, `{"type":"user","sessionId":"s1","cwd":"/p","entrypoint":"cli","timestamp":%q,"origin":{"kind":"human"},"message":{"content":%q}}`+"\n", ts, text)
			return
		}
		fmt.Fprintf(&sb, `{"type":"assistant","sessionId":"s1","cwd":"/p","timestamp":%q,"message":{"content":[{"type":"text","text":%q}]}}`+"\n", ts, text)
	}
	line("user", 0, "做 A")
	line("assistant", 5, "在改")
	line("assistant", 10, "A 好了")
	line("user", 20, "做 B")
	line("assistant", 30, "B 好了")
	if err := os.MkdirAll(filepath.Join(dir, "-p"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "-p", "s1.jsonl"), []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	r := &rater{e: e, dir: dir}
	sw, err := r.sessionWork("s1")
	if err != nil {
		t.Fatal(err)
	}
	near := func(x, want float64) bool { return math.Abs(x-want) < 0.01 }
	if sw.tasks != 2 || !near(sw.minutes[a], 10) || !near(sw.minutes[b], 20) || !near(sw.prompts[a], 1) || !near(sw.prompts[b], 1) {
		t.Fatalf("tasks=%d minutes=%v prompts=%v", sw.tasks, sw.minutes, sw.prompts)
	}
}

// 子代理在 A 写进展（10:10）前开始，算 A；10:20 的回复在 B 写进展（10:30）前，token 算 B。
// 同一次回复拆成两行写时 usage 相同，只算一次。
func TestSessionWorkCountsSubagents(t *testing.T) {
	e := testEnv(t)
	base := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	at := func(min int) string { return base.Add(time.Duration(min) * time.Minute).UTC().Format(time.RFC3339) }
	add := func(title string, min int) int64 {
		e.st.Now = func() time.Time { return base.Add(time.Duration(min) * time.Minute) }
		id, err := e.st.AddTask("/p", "s1", store.Patch{Title: ptrS(title), Log: title + "做完了"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := add("A", 10), add("B", 30)

	dir := t.TempDir()
	sub := filepath.Join(dir, "-p", "s1", "subagents")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	main := fmt.Sprintf(`{"type":"user","sessionId":"s1","cwd":"/p","timestamp":%q,"origin":{"kind":"human"},"message":{"content":"开始"}}`+"\n", at(0))
	if err := os.WriteFile(filepath.Join(dir, "-p", "s1.jsonl"), []byte(main), 0o600); err != nil {
		t.Fatal(err)
	}
	reply := func(min int, id string, tokens int) string {
		return fmt.Sprintf(`{"type":"assistant","isSidechain":true,"timestamp":%q,"message":{"id":%q,"usage":{"output_tokens":%d},"content":[]}}`+"\n", at(min), id, tokens)
	}
	agent := reply(5, "m1", 100) + reply(5, "m1", 100) + reply(20, "m2", 300)
	if err := os.WriteFile(filepath.Join(sub, "agent-x.jsonl"), []byte(agent), 0o600); err != nil {
		t.Fatal(err)
	}

	// Workflow 派出的子代理在 workflows/<wf_id>/ 下；同目录的 journal.jsonl 不是子代理
	wf := filepath.Join(sub, "workflows", "wf_1")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wf, "agent-y.jsonl"), []byte(reply(25, "m3", 50)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wf, "journal.jsonl"), []byte(reply(26, "m4", 999)), 0o600); err != nil {
		t.Fatal(err)
	}
	// 读不了的记录跳过，不能让整个会话算不出来
	if err := os.Symlink(filepath.Join(dir, "missing.jsonl"), filepath.Join(sub, "agent-broken.jsonl")); err != nil {
		t.Fatal(err)
	}

	sw, err := (&rater{e: e, dir: dir}).sessionWork("s1")
	if err != nil {
		t.Fatal(err)
	}
	if sw.agents[a] != 1 || sw.agents[b] != 1 || sw.tokens[a] != 100 || sw.tokens[b] != 350 {
		t.Fatalf("agents=%v tokens=%v", sw.agents, sw.tokens)
	}
}

func TestRateSkipsHiddenProjects(t *testing.T) {
	e := testEnv(t)
	if err := (config.Config{Port: config.DefaultPort, Exclude: []string{"/hidden"}}).Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	done := store.Done
	// 隐藏项目的任务更早完成、比一批的上限还多，也不能挡住后面的任务
	for i := range rateBatch + 1 {
		if _, err := e.st.AddTask("/hidden", "", store.Patch{Title: ptrS(fmt.Sprintf("隐藏 %d", i)), Status: &done}); err != nil {
			t.Fatal(err)
		}
	}
	shown, err := e.st.AddTask("/shown", "", store.Patch{Title: ptrS("显示的"), Status: &done})
	if err != nil {
		t.Fatal(err)
	}
	var prompt string
	r := &rater{e: e, dir: t.TempDir(), countLines: func() error { return nil },
		run: func(_ context.Context, _, _, p, _ string) ([]byte, error) {
			prompt = p
			return []byte(`{"items":[{"id":0,"level":2}]}`), nil
		}}
	if err := r.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(prompt, "显示的") || strings.Contains(prompt, "隐藏") {
		t.Fatalf("隐藏项目的任务不能交给模型: %s", prompt)
	}
	if w, _ := e.st.Workloads(); w[shown].Level != 2 {
		t.Fatalf("显示的任务应定级: %+v", w[shown])
	}
}
