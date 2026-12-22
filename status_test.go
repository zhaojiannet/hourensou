package main

import (
	"testing"

	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestDoneNeverPrecedesDoing(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	now := e.st.Now().Unix()
	id, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("改首页"), Status: ptrSt(store.Doing), At: now})
	e.st.UpdateTask(id, "", store.Patch{Status: ptrSt(store.Done), At: now - 300, Log: "Cloudflare 构建成功"})
	if tk, _ := e.st.Task(id); tk.DoneAt < tk.StartedAt {
		t.Fatalf("完成早于开始，周简报会一直列在进行中: 开始 %d 完成 %d", tk.StartedAt, tk.DoneAt)
	}
}

func TestReopenedTaskIsNotAtHundredPercent(t *testing.T) {
	e := testEnv(t)
	id, _ := e.st.AddTask(t.TempDir(), "s1", store.Patch{Title: ptrS("改首页"), Status: ptrSt(store.Done)})
	e.st.UpdateTask(id, "", store.Patch{Status: ptrSt(store.Doing)})
	if tk, _ := e.st.Task(id); tk.Progress >= 100 {
		t.Fatalf("改回进行中还是 %d%%", tk.Progress)
	}
}

func TestManualStageStopsAutoDone(t *testing.T) {
	e := testEnv(t)
	auto, push, verify := true, store.Push, store.Verify
	id, _ := e.st.AddTask(t.TempDir(), "s1", store.Patch{Title: ptrS("改首页"), Status: ptrSt(store.Doing), Stage: &push, AutoDone: &auto})
	e.st.UpdateTask(id, "", store.Patch{Stage: &verify, By: store.ByManual})
	if tk, _ := e.st.Task(id); tk.AutoDone || tk.Stage != store.Verify {
		t.Fatalf("手工改成待验证后不该再自动完成: %+v", tk)
	}
}
