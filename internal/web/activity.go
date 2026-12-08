package web

import (
	"slices"
	"strconv"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
)

// stat 是一项计数（提交、推送、构建）：今天、本周、总共各多少，悬停看说明。
type stat struct {
	Key                string // commits / pushes / builds，模板按它选图标
	Label              string
	Today, Week, Total int
	OK                 bool
	Title              string
	last               time.Time
	note               string // 最近一次构建的结果
	failed             bool   // 最近一次构建失败
	na                 string // 取不到时的原因
}

func countSince(ts []time.Time, since time.Time) int {
	n := 0
	for _, t := range ts {
		if !t.Before(since) {
			n++
		}
	}
	return n
}

func (sn *snapshot) clock(t time.Time) string {
	return MDHM(t.In(sn.now.Location()))
}

func (sn *snapshot) lastText(l *Lang, s stat) string {
	if s.last.IsZero() {
		return l.T("act_none")
	}
	text := l.T("act_last", "t", sn.clock(s.last))
	if s.note != "" {
		text += l.T("act_paren", "x", s.note)
	}
	return text
}

// rawStats 算一个项目的三项计数，Title 留给调用方按场合写。收集器还没跑完第一轮时返回 nil。
func (sn *snapshot) rawStats(l *Lang, root string) []stat {
	if sn.act == nil {
		return nil
	}
	p, ok := sn.act(root)
	if !ok {
		return nil
	}
	week := Monday(sn.now)
	commits := stat{Key: "commits", Label: l.T("act_commits"), OK: p.CommitsOK, na: l.T("act_na_git")}
	if p.CommitsOK {
		commits.Today, commits.Week = countSince(p.Commits, sn.today), countSince(p.Commits, week)
		commits.Total, commits.last = p.CommitsTotal, p.LastCommit
	}
	pushes := stat{Key: "pushes", Label: l.T("act_pushes"), OK: p.PushesOK, na: l.T("act_na_github")}
	if p.PushesOK {
		pushes.Today, pushes.Week, pushes.Total = countSince(p.Pushes, sn.today), countSince(p.Pushes, week), len(p.Pushes)
		if len(p.Pushes) > 0 {
			pushes.last = slices.MaxFunc(p.Pushes, time.Time.Compare)
		}
	}
	builds := stat{Key: "builds", Label: l.T("act_builds"), OK: p.BuildsOK, na: l.T("act_na_cf")}
	if p.BuildsOK {
		times := make([]time.Time, len(p.Builds))
		for i, b := range p.Builds {
			times[i] = b.At
		}
		builds.Today, builds.Week, builds.Total = countSince(times, sn.today), countSince(times, week), len(times)
		if len(p.Builds) > 0 {
			last := slices.MaxFunc(p.Builds, func(a, b activity.Build) int { return a.At.Compare(b.At) })
			outcome := last.Outcome
			if outcome == "" {
				outcome = "running"
			}
			builds.last, builds.note, builds.failed = last.At, l.T("build_"+outcome), outcome == activity.BuildFail
		}
	}
	return []stat{commits, pushes, builds}
}

// activityStats 是按项目页上一个项目的计数，悬停看最近一次。
func (sn *snapshot) activityStats(l *Lang, root string) []stat {
	stats := sn.rawStats(l, root)
	for i, s := range stats {
		detail := s.na
		if s.OK {
			detail = sn.lastText(l, s)
		}
		stats[i].Title = l.T("act_label", "x", s.Label, "y", detail)
	}
	return stats
}

// pulse 是页头上的汇总：activityRoots 里的仓库加起来，悬停看本周和最近一次。
func (sn *snapshot) pulse(l *Lang) []stat {
	var sum []stat
	for _, root := range sn.activityRoots() {
		stats := sn.rawStats(l, root)
		if stats == nil {
			continue
		}
		if sum == nil {
			sum = stats
			continue
		}
		for i, s := range stats {
			t := &sum[i]
			t.Today += s.Today
			t.Week += s.Week
			t.Total += s.Total
			t.OK = t.OK || s.OK
			if s.OK && s.last.After(t.last) {
				t.last, t.note, t.failed = s.last, s.note, s.failed
			}
		}
	}
	for i, s := range sum {
		detail := s.na
		if s.OK {
			detail = l.T("act_week_n", "n", s.Week) + l.T("sum_sep") + sn.lastText(l, s)
		}
		sum[i].Title = l.T("act_label", "x", s.Label, "y", detail)
	}
	return sum
}

// statGroup 是一组统计（今日、总计或某一周）：GitHub 图标那项的数字是提交数，推送数只放进悬停说明
type statGroup struct {
	Label string
	Items []statItem
}

type statItem struct {
	Key, Label, Title string
	N                 int
	OK                bool
	// Alert 直接显示在数字后面：悬停说明在手机上点不出来，构建失败这种要让人看到的放这里
	Alert string
}

// pairGroup 把提交、推送、构建三项合成 GitHub、Cloudflare 两项。cfTitle 为空时悬停只写构建次数
func pairGroup(l *Lang, label string, commits, pushes, builds stat, n func(stat) int, cfTitle string) statGroup {
	num := func(s stat) string {
		if !s.OK {
			return "—"
		}
		return strconv.Itoa(n(s))
	}
	if cfTitle == "" {
		cfTitle = builds.Label + " " + num(builds)
	}
	gh := statItem{Key: "pushes", Label: commits.Label, N: n(commits), OK: commits.OK,
		Title: commits.Label + " " + num(commits) + l.T("sum_sep") + pushes.Label + " " + num(pushes)}
	cf := statItem{Key: "builds", Label: builds.Label, N: n(builds), OK: builds.OK, Title: cfTitle}
	return statGroup{Label: label, Items: []statItem{gh, cf}}
}

// pulseGroups 是进度页标题下的今日、总计两组
func pulseGroups(l *Lang, sum []stat) []statGroup {
	by := map[string]stat{}
	for _, s := range sum {
		by[s.Key] = s
	}
	commits, pushes, builds := by["commits"], by["pushes"], by["builds"]
	if commits.Key == "" || builds.Key == "" {
		return nil
	}
	today := pairGroup(l, l.T("foot_today"), commits, pushes, builds, func(s stat) int { return s.Today }, builds.Title)
	if builds.failed {
		today.Items[1].Alert = l.T("build_last_fail")
	}
	return []statGroup{
		today,
		pairGroup(l, l.T("foot_total"), commits, pushes, builds, func(s stat) int { return s.Total }, builds.Title),
	}
}

func countIn(ts []time.Time, start, end time.Time) int {
	n := 0
	for _, t := range ts {
		if !t.Before(start) && t.Before(end) {
			n++
		}
	}
	return n
}

// rangePulse 是 [start, end) 这段时间 activityRoots 里的仓库合计的次数，简报页用。收集器还没跑完第一轮时返回 nil。
// 收集器只留本周一以后的提交时间，更早的周现查 git log；推送、构建有存档，按时间筛就行
func (sn *snapshot) rangePulse(l *Lang, start, end time.Time) *statGroup {
	if sn.act == nil {
		return nil
	}
	commits := stat{Key: "commits", Label: l.T("act_commits")}
	pushes := stat{Key: "pushes", Label: l.T("act_pushes")}
	builds := stat{Key: "builds", Label: l.T("act_builds")}
	seen := false
	for _, root := range sn.activityRoots() {
		p, ok := sn.act(root)
		if !ok {
			continue
		}
		seen = true
		if p.CommitsOK {
			times := p.Commits
			if start.Before(Monday(sn.now)) {
				var err error
				if times, _, err = activity.CommitTimes(root, start); err != nil {
					continue
				}
			}
			commits.OK, commits.Total = true, commits.Total+countIn(times, start, end)
		}
		if p.PushesOK {
			pushes.OK, pushes.Total = true, pushes.Total+countIn(p.Pushes, start, end)
		}
		if p.BuildsOK {
			times := make([]time.Time, len(p.Builds))
			for i, b := range p.Builds {
				times[i] = b.At
			}
			builds.OK, builds.Total = true, builds.Total+countIn(times, start, end)
		}
	}
	if !seen {
		return nil
	}
	g := pairGroup(l, "", commits, pushes, builds, func(s stat) int { return s.Total }, "")
	return &g
}
