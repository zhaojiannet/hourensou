package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestTodoDoneInAnotherProjectIsCleared(t *testing.T) {
	e := testEnv(t)
	shop, admin := t.TempDir(), t.TempDir()
	doing := store.Doing
	id, _ := e.st.AddTask(shop, "s0", store.Patch{Title: ptrS("博客换评论组件"), Status: &doing, Todo: ptrS("补发订阅确认信")})
	other, _ := e.st.AddTask(shop, "s0", store.Patch{Title: ptrS("没有待办的"), Status: &doing})
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"add","title":"整理邮件模板","status":"doing","log":"模板已整理","awaited_by":[%d]},
{"action":"update","id":%d,"status":"cancelled","title":"改坏的标题","todo_done":true,"log":"订阅确认信已补发"},
{"action":"update","id":%d,"status":"done","log":"不该改"}]}`, id, id, other), nil
	})
	writeTranscript(t, s, "s1", admin, e.st.Now().Add(-5*time.Minute), "把订阅确认信补发一遍")
	s.tick(context.Background())
	if p := (*prompts)[0]; !strings.Contains(p, "待办：补发订阅确认信") || strings.Contains(p, "没有待办的") {
		t.Fatalf("整理时应列出别的项目里有待办的任务，只列这种: %s", p)
	}
	tk, _ := e.st.Task(id)
	if tk.Todo != "" || tk.Status != store.Doing || tk.Title != "博客换评论组件" || tk.WaitTask != 0 {
		t.Fatalf("只应清掉待办: %+v", tk)
	}
	if logs, _ := e.st.Logs(id); !slices.ContainsFunc(logs, func(l store.Log) bool { return l.Text == "订阅确认信已补发" }) {
		t.Fatalf("应记下进展: %+v", logs)
	}
	if mine, _ := e.st.SessionTaskIDs("s1"); mine[id] {
		t.Fatal("不能算成这个会话的任务")
	}
	if tk, _ := e.st.Task(other); tk.Status != store.Doing {
		t.Fatalf("没列给模型的任务不能改: %+v", tk)
	}
}

func TestPrivateSessionSettlesWithoutLog(t *testing.T) {
	e := testEnv(t)
	shop, admin := t.TempDir(), t.TempDir()
	doing, private := store.Doing, true
	id, _ := e.st.AddTask(shop, "s0", store.Patch{Title: ptrS("公开的页面"), Status: &doing, WaitNote: ptrS("等域名转移生效")})
	e.st.AddTask(admin, "s1", store.Patch{Title: ptrS("保密的合同"), Status: &doing, Private: &private})
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"unblock":true,"log":"保密的合同谈完，域名已转移"}]}`, id), nil
	})
	writeTranscript(t, s, "s1", admin, e.st.Now().Add(-5*time.Minute), "域名转过来了")
	s.tick(context.Background())
	if tk, _ := e.st.Task(id); tk.WaitNote != "" {
		t.Fatalf("应解除受阻: %+v", tk)
	}
	logs, _ := e.st.Logs(id)
	for _, l := range logs {
		if strings.Contains(l.Text, "保密") {
			t.Fatalf("做过不公开任务的会话不能往公开任务写进展: %+v", logs)
		}
	}
}

func TestReviewFinishesWaitingTaskAndKeepsLeftoverStep(t *testing.T) {
	e := testEnv(t)
	root, other := t.TempDir(), t.TempDir()
	doing, private := store.Doing, true
	now := time.Date(2026, 12, 22, config.DefaultReviewHour, 5, 0, 0, time.Local)
	e.st.Now = func() time.Time { return now }
	id, _ := e.st.AddTask(root, "s0", store.Patch{Title: ptrS("相册插件提交审核"), Status: &doing, WaitNote: ptrS("等插件商店审核"), Private: &private})
	e.st.AddTask(other, "s1", store.Patch{Title: ptrS("别处的事"), Status: &doing, Log: "别处的进展"})
	e.st.AddTask(other, "s2", store.Patch{Title: ptrS("保密的事"), Status: &doing, Private: &private, Log: "保密的进展"})
	s, prompts := testSummarizer(t, e, func(p string) (string, error) {
		if !strings.Contains(p, "相册插件提交审核") {
			return `{"ops":[]}`, nil
		}
		return fmt.Sprintf(`{"ops":[{"action":"add","title":"审核通过后写介绍文章","status":"planned","follows":%d,"log":""},
{"action":"add","title":"凭空多出来的","status":"planned","log":""},
{"action":"update","id":%d,"status":"done","log":"插件已提交，等插件商店审核"}]}`, id, id), nil
	})
	delete(s.retry, metaReview)
	s.tick(context.Background())
	var found bool
	for _, p := range *prompts {
		if strings.Contains(p, "相册插件提交审核") {
			found = true
			if !strings.Contains(p, "别处的进展") || strings.Contains(p, "保密的进展") {
				t.Fatalf("复查有受阻的项目时应带上别的项目里公开任务的进展: %s", p)
			}
		}
	}
	if !found {
		t.Fatal("没有复查")
	}
	tasks, _ := e.st.Tasks(root)
	if len(tasks) != 2 {
		t.Fatalf("只应另建剩下的那一步: %+v", tasks)
	}
	for _, tk := range tasks {
		switch tk.ID {
		case id:
			if tk.Status != store.Done {
				t.Fatalf("应标完成: %+v", tk)
			}
		default:
			if tk.Title != "审核通过后写介绍文章" || tk.Status != store.Planned || tk.Follows != id || !tk.Private {
				t.Fatalf("剩下那步应接着原任务，原任务不公开时也不公开: %+v", tk)
			}
		}
	}
}

func TestSettleBeforePrivateTaskInSameBatchKeepsLogOut(t *testing.T) {
	e := testEnv(t)
	blog, notes := t.TempDir(), t.TempDir()
	doing, private := store.Doing, true
	open, _ := e.st.AddTask(blog, "s0", store.Patch{Title: ptrS("公开的页面"), Status: &doing, Todo: ptrS("补发订阅确认信")})
	hidden, _ := e.st.AddTask(notes, "s0", store.Patch{Title: ptrS("保密的合同"), Status: &doing, Private: &private})
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"todo_done":true,"log":"保密的合同谈完，确认信已发"},
{"action":"update","id":%d,"progress":50,"log":"谈到一半"}]}`, open, hidden), nil
	})
	writeTranscript(t, s, "s1", notes, e.st.Now().Add(-5*time.Minute), "接着谈合同")
	s.tick(context.Background())
	if tk, _ := e.st.Task(open); tk.Todo != "" {
		t.Fatalf("应清掉待办: %+v", tk)
	}
	logs, _ := e.st.Logs(open)
	for _, l := range logs {
		if strings.Contains(l.Text, "保密") {
			t.Fatalf("清待办排在前面时也不能带出不公开任务的内容: %+v", logs)
		}
	}
}

func TestLeftoverStepOfUnknownTaskIsDropped(t *testing.T) {
	tasks := []store.Task{{ID: 1}}
	ops := existingOnly([]op{
		{Action: "update", ID: 9, Status: "done"},
		{Action: "add", Status: "planned", Title: "没给模型看过的", Follows: 9},
		{Action: "add", Status: "planned", Title: "剩下的一步", Follows: 1},
		{Action: "update", ID: 1, Status: "done"},
	}, tasks)
	if len(ops) != 2 || ops[0].ID != 1 || ops[1].Title != "剩下的一步" {
		t.Fatalf("只留下给模型看过的任务和它剩下的一步: %+v", ops)
	}
}
