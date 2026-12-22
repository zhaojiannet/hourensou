package web

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/store"
)

// Monday 返回 t 所在那一周的周一零点，时区沿用 t 的。
func Monday(t time.Time) time.Time {
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	offset := (int(d.Weekday()) + 6) % 7
	return d.AddDate(0, 0, -offset)
}

type weekGroups struct {
	Done, Doing, Blocked []store.Task
	DoneAt               map[int64]int64
}

// classifyWeek 按状态记录推算 [start, end) 这一周：周内变成已完成的算「完成了」，按周内完成的时间排，新的在前；
// 周内某个时候在做、又没完成的算「进行中」。受阻标记不记历史，只有本周（current）把现在受阻的放进「受阻」。
func classifyWeek(tasks []store.Task, logs []store.Log, start, end time.Time, current bool) weekGroups {
	events := map[int64][]store.Log{}
	for _, l := range logs {
		events[l.TaskID] = append(events[l.TaskID], l)
	}
	s, e := start.Unix(), end.Unix()
	doneAt := map[int64]int64{}
	g := weekGroups{DoneAt: doneAt}
	for _, t := range tasks {
		var atStart, atEnd store.Status
		doingInWeek, doneInWeek := false, false
		for _, ev := range events[t.ID] {
			if ev.At < s {
				atStart = ev.Status
			}
			if ev.At < e {
				atEnd = ev.Status
			}
			if ev.At >= s && ev.At < e {
				switch ev.Status {
				case store.Doing:
					doingInWeek = true
				case store.Done:
					doneInWeek = true
					doneAt[t.ID] = ev.At
				}
			}
		}
		switch {
		case atEnd == store.Done && doneInWeek:
			g.Done = append(g.Done, t)
		case atEnd == store.Doing || (atEnd != store.Cancelled && atEnd != store.Done && (atStart == store.Doing || doingInWeek)):
			if current && t.Status == store.Doing && (t.WaitTask != 0 || t.WaitNote != "") {
				g.Blocked = append(g.Blocked, t)
			} else {
				g.Doing = append(g.Doing, t)
			}
		}
	}
	slices.SortStableFunc(g.Done, func(a, b store.Task) int {
		return cmp.Or(cmp.Compare(doneAt[b.ID], doneAt[a.ID]), cmp.Compare(b.ID, a.ID))
	})
	return g
}

type weekItem struct {
	card
	Pct bool
}

type weekGroup struct {
	Kind  string
	Name  string
	Items []weekItem
}

type weekPage struct {
	Title  string
	Range  string
	Prev   string
	Next   string
	Groups []weekGroup
	Report string
	// Pulse 是这一周的 GitHub、Cloudflare 次数，收集器还没跑完第一轮时为 nil
	Pulse *statGroup
}

func (s *Server) weekPage(sn *snapshot, l *Lang, monday time.Time) (weekPage, error) {
	logs, err := s.st.StatusLogs()
	if err != nil {
		return weekPage{}, err
	}
	var tasks []store.Task
	for _, t := range sn.tasks {
		if sn.shown(t) {
			tasks = append(tasks, t)
		}
	}
	end := monday.AddDate(0, 0, 7)
	current := Monday(sn.now)
	g := classifyWeek(tasks, logs, monday, end, monday.Equal(current))
	for _, ts := range [][]store.Task{g.Doing, g.Blocked} {
		sn.sortTasks(ts)
	}
	p := weekPage{Range: l.WeekRange(monday), Prev: monday.AddDate(0, 0, -7).Format(time.DateOnly), Pulse: sn.rangePulse(l, monday, end)}
	if monday.Equal(current) {
		p.Title = l.T("week")
	} else {
		p.Title = l.T("week_past")
	}
	if monday.Before(current) {
		p.Next = end.Format(time.DateOnly)
	}
	add := func(kind, name string, ts []store.Task, pct bool) {
		grp := weekGroup{Kind: kind, Name: name}
		for _, t := range ts {
			c := sn.card(l, t)
			if kind == "done" {
				c.Finished = l.T("finished", "d", MD(time.Unix(g.DoneAt[t.ID], 0).In(sn.now.Location())))
			}
			grp.Items = append(grp.Items, weekItem{card: c, Pct: pct})
		}
		p.Groups = append(p.Groups, grp)
	}
	add("done", l.T("w_done"), g.Done, false)
	add("doing", l.T("w_doing"), g.Doing, true)
	if monday.Equal(current) {
		add("wait", l.T("w_wait"), g.Blocked, true)
	}
	_, week := monday.ISOWeek()
	p.Report = report(l, sn, week, monday, g)
	return p, nil
}

// report 生成「复制成文字」的简报，用当前页面的语言。
func report(l *Lang, sn *snapshot, week int, monday time.Time, g weekGroups) string {
	var b strings.Builder
	line := func(s string) { b.WriteString(s); b.WriteByte('\n') }
	line(l.T("report_head", "n", week, "a", MD(monday), "b", MD(monday.AddDate(0, 0, 6))))
	sep := l.T("report_sep")

	line(l.T("w_done"))
	for _, t := range g.Done {
		d := MD(time.Unix(g.DoneAt[t.ID], 0).In(sn.now.Location()))
		line(l.T("report_done", "p", sn.name(t.Project), "t", t.Title, "d", d))
	}
	if len(g.Done) == 0 {
		line(l.T("report_none"))
	}

	line(l.T("w_doing"))
	for _, t := range g.Doing {
		var parts []string
		if !sn.card(l, t).Held {
			parts = append(parts, l.T("report_pct", "n", t.Progress))
		}
		if t.Due != "" && t.Status != store.Done {
			parts = append(parts, l.T("report_due", "d", MDString(t.Due)))
		}
		if sn.overdueDays(t) > 0 {
			parts = append(parts, l.T("report_late"))
		}
		if len(parts) == 0 {
			parts = append(parts, statusLabel(l, t.Status))
		}
		line(l.T("report_item", "p", sn.name(t.Project), "t", t.Title, "x", strings.Join(parts, sep)))
	}
	if len(g.Doing) == 0 {
		line(l.T("report_none"))
	}

	if !monday.Equal(Monday(sn.now)) {
		return strings.TrimRight(b.String(), "\n")
	}
	line(l.T("w_wait"))
	for _, t := range g.Blocked {
		w := sn.wait(l, t)
		target := w.Title
		if target == "" {
			target = w.Note
		} else if w.Note != "" {
			target += " · " + w.Note
		}
		x := l.T("report_wait", "x", target)
		if w.Done {
			x = l.T("report_go", "x", target)
		}
		line(l.T("report_item", "p", sn.name(t.Project), "t", t.Title, "x", x))
	}
	if len(g.Blocked) == 0 {
		line(l.T("report_none"))
	}
	return strings.TrimRight(b.String(), "\n")
}

func parseWeek(q string, now time.Time) (time.Time, error) {
	if q == "" {
		return Monday(now), nil
	}
	t, err := time.ParseInLocation(time.DateOnly, q, now.Location())
	if err != nil {
		return time.Time{}, fmt.Errorf("bad week %q", q)
	}
	return Monday(t), nil
}
