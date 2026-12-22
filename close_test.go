package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/proc"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func ptrSt(s store.Status) *store.Status { return &s }

func noOps(string) (string, error) { return `{"ops":[]}`, nil }

func TestCloseSeesRepliesFromAnyProjectAndAge(t *testing.T) {
	e := testEnv(t)
	a, b := gitRepo(t), gitRepo(t)
	s, prompts := testSummarizer(t, e, noOps)
	now := e.st.Now()
	e.st.Now = func() time.Time { return now.Add(-4 * 24 * time.Hour) }
	e.st.AddTask(b, "s1", store.Patch{Title: ptrS("改 b"), Status: ptrSt(store.Doing)})
	e.st.RecordReply("s1", b, "全部做完并核对过了")
	e.st.RegisterProc(1, "x", "s1", a)
	e.st.Now = func() time.Time { return now }
	if err := s.closeSession(context.Background(), config.Config{}, "s1"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*prompts)[0], "全部做完并核对过了") {
		t.Fatal("会话在别的项目启动、最后回复在四天前时，收尾也要看到回复")
	}
}

func TestCloseLeavesOutRepliesOfProjectHiddenLater(t *testing.T) {
	e := testEnv(t)
	hidden, b := gitRepo(t), gitRepo(t)
	s, prompts := testSummarizer(t, e, noOps)
	e.st.RegisterProc(1, "x", "s1", hidden)
	e.st.AddTask(b, "s1", store.Patch{Title: ptrS("改 b"), Status: ptrSt(store.Doing)})
	e.st.RecordReply("s1", hidden, "隐藏项目里的内容")
	if err := s.closeSession(context.Background(), config.Config{Exclude: []string{hidden}}, "s1"); err != nil {
		t.Fatal(err)
	}
	if len(*prompts) != 1 || strings.Contains((*prompts)[0], "隐藏项目里的内容") {
		t.Fatalf("后来隐藏的项目，以前的回复不该写进别的项目的任务: %v", *prompts)
	}
}

func TestResumedSessionIsNotClosedWhenOldProcessIsGone(t *testing.T) {
	e := testEnv(t)
	a := gitRepo(t)
	e.st.AddTask(a, "s1", store.Patch{Title: ptrS("改 a"), Status: ptrSt(store.Doing)})
	e.st.RegisterProc(1, "old", "s1", a)
	e.st.RegisterProc(2, "new", "s1", a)
	s, prompts := testSummarizer(t, e, noOps)
	alive := true
	s.alive = func(p proc.Info) bool { return alive && p.PID == 2 }
	s.closeEnded(context.Background(), config.Config{})
	ps, _ := e.st.Procs()
	if len(*prompts) != 0 || len(ps) != 1 || ps[0].PID != 2 {
		t.Fatalf("恢复后还在用的会话不该收尾: 调用 %d 次，登记 %v", len(*prompts), ps)
	}
	alive = false
	s.closeEnded(context.Background(), config.Config{})
	if ps, _ = e.st.Procs(); len(*prompts) != 1 || len(ps) != 0 {
		t.Fatalf("进程都没了才收尾: 调用 %d 次，登记 %v", len(*prompts), ps)
	}
}

func TestClearedSessionClosesEvenIfHookWasMissedAndModelFails(t *testing.T) {
	e := testEnv(t)
	a := gitRepo(t)
	now := e.st.Now()
	e.st.Now = func() time.Time { return now }
	e.st.AddTask(a, "s1", store.Patch{Title: ptrS("改 a"), Status: ptrSt(store.Doing)})
	e.st.RegisterProc(1, "p", "s1", a)
	e.st.RegisterProc(1, "p", "s2", a)
	fail := true
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		if fail {
			return "", errors.New("limit")
		}
		return `{"ops":[]}`, nil
	})
	s.alive = func(proc.Info) bool { return true }
	for range 5 {
		s.closeEnded(context.Background(), config.Config{})
	}
	if len(*prompts) != 1 {
		t.Fatalf("失败后要隔一段时间再试，现在连着调了 %d 次", len(*prompts))
	}
	fail = false
	now = now.Add(summarizeRetry)
	s.closeEnded(context.Background(), config.Config{})
	s.closeEnded(context.Background(), config.Config{})
	if q, _ := e.st.QueuedCloses(); len(*prompts) != 2 || len(q) != 0 {
		t.Fatalf("恢复后应收尾一次: 调用 %d 次，还排着 %v", len(*prompts), q)
	}
}

func TestReviewRetriesOnlyTheFailedProject(t *testing.T) {
	e := testEnv(t)
	good, bad := gitRepo(t), gitRepo(t)
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.Local)
	e.st.Now = func() time.Time { return now }
	e.st.AddTask(good, "", store.Patch{Title: ptrS("好的"), Status: ptrSt(store.Doing)})
	e.st.AddTask(bad, "", store.Patch{Title: ptrS("坏的"), Status: ptrSt(store.Doing)})
	n := map[string]int{}
	s, _ := testSummarizer(t, e, func(p string) (string, error) {
		if strings.Contains(p, "坏的") {
			n["坏的"]++
			return "", errors.New("timeout")
		}
		n["好的"]++
		return `{"ops":[]}`, nil
	})
	delete(s.retry, metaReview)
	for range 3 {
		s.maybeReview(context.Background(), config.Config{})
		now = now.Add(summarizeRetry)
	}
	if n["好的"] != 1 || n["坏的"] != 3 {
		t.Fatalf("只重试失败的项目: %v", n)
	}
}
