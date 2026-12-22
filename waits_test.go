package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestHandoffAcrossProjectsResolvesWait(t *testing.T) {
	e := testEnv(t)
	web, api := t.TempDir(), t.TempDir()
	doing := store.Doing
	note := "等接口会话做好数据接口"
	waiting, _ := e.st.AddTask(web, "s0", store.Patch{Title: ptrS("报表页接新数据接口"), Status: &doing, WaitNote: &note})
	plain, _ := e.st.AddTask(web, "s0", store.Patch{Title: ptrS("没受阻的"), Status: &doing})

	var handoff string
	s, prompts := testSummarizer(t, e, func(p string) (string, error) {
		if strings.Contains(p, "它在等的任务") {
			return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"done","log":"数据接口已上线，这件事完成"}]}`, waiting), nil
		}
		handoff = p
		return fmt.Sprintf(`{"ops":[{"action":"add","title":"数据接口按新格式输出","status":"doing","log":"接手需求","awaited_by":[%d,%d]}]}`, waiting, plain), nil
	})
	writeTranscript(t, s, "s1", api, e.st.Now().Add(-5*time.Minute), "按报表页那边定的格式做数据接口")
	s.tick(context.Background())

	if !strings.Contains(handoff, note) || strings.Contains(handoff, "没受阻的") {
		t.Fatalf("整理时应列出别的项目里受阻在等的任务，只列这种: %s", handoff)
	}
	tasks, _ := e.st.Tasks(api)
	if len(tasks) != 1 {
		t.Fatalf("api tasks = %+v", tasks)
	}
	impl := tasks[0].ID
	if tk, _ := e.st.Task(waiting); tk.WaitTask != impl || tk.Status != store.Doing {
		t.Fatalf("受阻任务应改成等接手的任务: %+v", tk)
	}
	if tk, _ := e.st.Task(plain); tk.WaitTask != 0 {
		t.Fatalf("没在等的任务不能被 awaited_by 关联: %+v", tk)
	}

	n := len(*prompts)
	s.tick(context.Background())
	if len(*prompts) != n {
		t.Fatal("等的任务没完成，不应调模型")
	}

	done := store.Done
	if err := e.st.UpdateTask(impl, "", store.Patch{Status: &done, Log: "已上线"}); err != nil {
		t.Fatal(err)
	}
	s.tick(context.Background())
	if len(*prompts) != n+1 || !strings.Contains((*prompts)[n], "数据接口按新格式输出") || !strings.Contains((*prompts)[n], "已上线") {
		t.Fatalf("等的任务完成后应把两条交给模型判断: %v", (*prompts)[n:])
	}
	if tk, _ := e.st.Task(waiting); tk.Status != store.Done || tk.WaitTask != 0 {
		t.Fatalf("模型判断办成了应标完成: %+v", tk)
	}
	s.tick(context.Background())
	if len(*prompts) != n+1 {
		t.Fatal("处理过的不应再调模型")
	}
}

func TestResolveWaitUnblocksWhenModelKeepsIt(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	doing, cancelled := store.Doing, store.Cancelled
	target, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("接口改版"), Status: &doing})
	waiting, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("页面接新接口"), Status: &doing, WaitTask: &target, WaitNote: ptrS("等接口")})
	if err := e.st.UpdateTask(target, "", store.Patch{Status: &cancelled, Reason: ptrS("不做了")}); err != nil {
		t.Fatal(err)
	}
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	s.tick(context.Background())
	s.tick(context.Background())
	if len(*prompts) != 1 {
		t.Fatalf("应只问一次模型，实际 %d 次", len(*prompts))
	}
	if tk, _ := e.st.Task(waiting); tk.Status != store.Doing || tk.WaitTask != 0 || tk.WaitNote != "" {
		t.Fatalf("模型没解除也要解除受阻，免得每轮重问: %+v", tk)
	}
}

func TestWaitsKeepPrivateTasksOutOfPrompts(t *testing.T) {
	e := testEnv(t)
	web, api := t.TempDir(), t.TempDir()
	doing, done, private := store.Doing, store.Done, true
	e.st.AddTask(web, "s0", store.Patch{Title: ptrS("保密的受阻任务"), Status: &doing, WaitNote: ptrS("等保密的接口"), Private: &private})
	target, _ := e.st.AddTask(api, "s0", store.Patch{Title: ptrS("保密的接口改版"), Status: &done, Private: &private, Log: "保密的结果"})
	waiting, _ := e.st.AddTask(web, "s0", store.Patch{Title: ptrS("公开的页面"), Status: &doing, WaitTask: &target})
	s, prompts := testSummarizer(t, e, func(string) (string, error) { return `{"ops":[]}`, nil })
	writeTranscript(t, s, "s1", api, e.st.Now().Add(-5*time.Minute), "做接口")
	s.tick(context.Background())
	if len(*prompts) != 2 {
		t.Fatalf("应整理一次、判断受阻一次，实际 %d 次", len(*prompts))
	}
	// 整理 api 自己的对话时本来就看得到 api 的任务，只查别的项目的
	if strings.Contains((*prompts)[0], "保密的受阻任务") || strings.Contains((*prompts)[0], "等保密的接口") {
		t.Fatalf("不公开的受阻任务不能列给别的会话: %s", (*prompts)[0])
	}
	if p := (*prompts)[1]; !strings.Contains(p, "公开的页面") || strings.Contains(p, "保密") {
		t.Fatalf("判断公开任务时不能带上不公开任务的内容: %s", p)
	}
	if tk, _ := e.st.Task(waiting); tk.WaitTask != 0 {
		t.Fatalf("应照常解除受阻: %+v", tk)
	}
}

func TestResolvedWaitKeepsNewReason(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	target, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("前置"), Status: ptrSt(store.Done)})
	note := "等前置做完"
	id, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("后续"), Status: ptrSt(store.Doing), WaitTask: &target, WaitNote: &note})
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"wait_note":"等客户回复","log":"前置好了"}]}`, id), nil
	})
	s.resolveWaits(context.Background(), config.Config{})
	if tk, _ := e.st.Task(id); tk.WaitTask != 0 || tk.WaitNote != "等客户回复" {
		t.Fatalf("应换成新的受阻原因: %+v", tk)
	}
}
