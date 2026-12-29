package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestLastStepInAnotherProjectFinishesTask(t *testing.T) {
	e := testEnv(t)
	shop, admin := t.TempDir(), t.TempDir()
	doing := store.Doing
	add := func(title, todo, wait string) int64 {
		id, err := e.st.AddTask(shop, "s0", store.Patch{Title: ptrS(title), Status: &doing, Todo: ptrS(todo), WaitNote: ptrS(wait)})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	last := add("导入旧库存", "在正式环境跑一次", "")
	waiting := add("换支付方式", "", "等后台开放接口")
	both := add("换评论组件", "补发确认信", "等设计稿")
	untouched := add("改首页", "部署首页", "")
	s, _ := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[
{"action":"update","id":%d,"status":"done","todo_done":true,"log":"正式环境已跑完"},
{"action":"update","id":%d,"status":"done","unblock":true,"log":"接口已开放并接好"},
{"action":"update","id":%d,"status":"done","todo_done":true,"log":"确认信已补发"},
{"action":"update","id":%d,"status":"done","log":"没说待办办成了"}]}`, last, waiting, both, untouched), nil
	})
	writeTranscript(t, s, "s1", admin, e.st.Now().Add(-5*time.Minute), "把剩下的几步都跑一遍")
	s.tick(context.Background())
	for _, c := range []struct {
		name string
		id   int64
		want store.Status
	}{
		{"最后的待办在别的项目办完，直接完成", last, store.Done},
		{"等的事在别的项目办完，直接完成", waiting, store.Done},
		{"还在等别的事，只清待办", both, store.Doing},
		{"没说待办办成，不改", untouched, store.Doing},
	} {
		tk, _ := e.st.Task(c.id)
		if tk.Status != c.want {
			t.Errorf("%s: %+v", c.name, tk)
		}
	}
	if tk, _ := e.st.Task(both); tk.Todo != "" || tk.WaitNote == "" {
		t.Errorf("待办清掉，在等的留着: %+v", tk)
	}
	if mine, _ := e.st.SessionTaskIDs("s1"); mine[last] {
		t.Error("不能算成这个会话的任务")
	}
}

func TestLeftoverResumesOnItsDay(t *testing.T) {
	e := testEnv(t)
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.Local)
	e.st.Now = func() time.Time { return now }
	doing, scheduled, planned, verify := store.Doing, store.Scheduled, store.Planned, store.Verify
	add := func(title string) int64 {
		id, err := e.st.AddTask(t.TempDir(), "s0", store.Patch{Title: ptrS(title), Status: &doing, PlanStart: ptrS("2026-12-20"), Log: "已上线，切换后还要核对订单"})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	left, mistaken, material := add("切换保修规则"), add("误记成进行中的"), add("分类配件")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.UpdateTask(left, "s0", store.Patch{Status: &scheduled, Stage: &verify}); err == nil {
		t.Fatal("留着过去的日期应报错，不然马上又回到进行中")
	}
	must(e.st.UpdateTask(left, "s0", store.Patch{Status: &scheduled, Stage: &verify, PlanStart: ptrS("2027-01-01")}))
	must(e.st.UpdateTask(mistaken, "s0", store.Patch{Status: &scheduled, PlanStart: ptrS("2027-01-01")}))
	must(e.st.UpdateTask(material, "s0", store.Patch{Status: &planned, Stage: &verify}))
	must(e.st.UpdateTask(material, "s0", store.Patch{Status: &scheduled, PlanStart: ptrS("2027-01-01")}))
	if err := e.st.UpdateTask(left, "s0", store.Patch{PlanStart: ptrS("")}); err == nil {
		t.Fatal("已排期的不能清掉日期")
	}
	status := func(id int64) string { tk, _ := e.st.Task(id); return string(tk.Status) + "/" + string(tk.Stage) }

	now = time.Date(2026, 12, 31, 23, 59, 0, 0, time.Local)
	advance(e.st, &activity.Collector{})
	if got := status(left); got != "scheduled/verify" {
		t.Fatalf("没到那天不动: %s", got)
	}
	now = time.Date(2027, 1, 1, 0, 1, 0, 0, time.Local)
	advance(e.st, &activity.Collector{})
	if a, b, c := status(left), status(material), status(mistaken); a != "doing/verify" || b != "doing/verify" || c != "scheduled/" {
		t.Fatalf("只有尾巴回到进行中、待验证: %s %s %s", a, b, c)
	}
	s, _ := testSummarizer(t, e, nil)
	if last, _ := s.lastLog(left); last != "已上线，切换后还要核对订单" {
		t.Fatalf("还剩什么的记录不能被挤掉: %s", last)
	}
}

func TestLeftoverFromModel(t *testing.T) {
	e := testEnv(t)
	shop, admin := t.TempDir(), t.TempDir()
	doing, planned, verify := store.Doing, store.Planned, store.Verify
	stale, _ := e.st.AddTask(admin, "s1", store.Patch{Title: ptrS("切换保修规则"), Status: &doing, PlanStart: ptrS("2020-01-01")})
	material, _ := e.st.AddTask(shop, "s0", store.Patch{Title: ptrS("分类配件"), Status: &doing, Log: "还差 13 个型号的说明"})
	idea, _ := e.st.AddTask(shop, "s0", store.Patch{Title: ptrS("以后再做的"), Status: &planned})
	if err := e.st.UpdateTask(material, "s0", store.Patch{Status: &planned, Stage: &verify}); err != nil {
		t.Fatal(err)
	}
	s, prompts := testSummarizer(t, e, func(string) (string, error) {
		return fmt.Sprintf(`{"ops":[{"action":"update","id":%d,"status":"scheduled","stage":"verify","log":"等切换"},
{"action":"update","id":%d,"status":"done","log":"13 个型号已分好"},{"action":"update","id":%d,"status":"done","log":"不该改"}]}`, stale, material, idea), nil
	})
	writeTranscript(t, s, "s1", admin, e.st.Now().Add(-5*time.Minute), "13 个型号是这些，分好")
	s.tick(context.Background())
	if p := (*prompts)[0]; !strings.Contains(p, "只剩尾巴；进度 0%；最近的记录：还差 13 个型号的说明") || strings.Contains(p, "以后再做的") {
		t.Fatalf("别的项目里只剩尾巴的要列出来，带上记录: %s", p)
	}
	status := func(id int64) string { tk, _ := e.st.Task(id); return string(tk.Status) + "/" + string(tk.Stage) }
	if a, b, c := status(stale), status(material), status(idea); a != "planned/verify" || b != "done/" || c != "planned/" {
		t.Fatalf("没给新日期的记成未排期；尾巴在别处办完的完成: %s %s %s", a, b, c)
	}
}
