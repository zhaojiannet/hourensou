package web

import (
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestPastWeekUsesItsOwnDoneDateAndHidesCancelled(t *testing.T) {
	f := setup(t)
	at := func(m time.Month, d int) int64 { return time.Date(2026, m, d, 10, 0, 0, 0, time.Local).Unix() }
	title := "上周做完本周又改"
	id, _ := f.st.AddTask("/w/m", "s1", store.Patch{Title: &title, Status: ptr(store.Done), At: at(11, 25)})
	f.st.UpdateTask(id, "s1", store.Patch{Log: "再调", Redone: true, At: at(12, 1)})
	gone := "上周在做本周取消"
	cid, _ := f.st.AddTask("/w/m", "s1", store.Patch{Title: &gone, Status: ptr(store.Doing), At: at(11, 25)})
	f.st.UpdateTask(cid, "", store.Patch{Status: ptr(store.Cancelled), Reason: ptr("不做了")})
	_, body := f.do(t, "GET", "/zh/week?w=2026-11-23", nil, "pw")
	if !strings.Contains(body, title+"（11-25）") {
		i := strings.Index(body, "report-text")
		t.Fatalf("往周的完成日期应是那一周的: %s", body[max(i, 0):])
	}
	if strings.Contains(body, gone) {
		t.Fatal("取消的任务点开是 404，简报里也不列")
	}
}

func TestWaitNoteDoesNotRepeatWaiting(t *testing.T) {
	for in, want := range map[string]string{"等收件邮箱": "收件邮箱", "等待客户回信": "客户回信", "客户回信": "客户回信", "等级审核": "等级审核", "等": "等"} {
		if got := trimWaiting(in); got != want {
			t.Errorf("%s: 得到 %s，应为 %s", in, got, want)
		}
	}
}
