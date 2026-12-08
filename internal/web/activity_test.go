package web

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestActivityStats(t *testing.T) {
	langs, err := loadLangs()
	if err != nil {
		t.Fatal(err)
	}
	l := langs["zh"]
	loc := time.FixedZone("JST", 9*3600)
	now := time.Date(2026, 12, 2, 18, 0, 0, 0, loc) // 周三
	at := func(day, hour int) time.Time { return time.Date(2026, 12, day, hour, 0, 0, 0, loc) }
	p := activity.Project{
		Commits: []time.Time{at(2, 9), at(2, 10), at(1, 15)}, LastCommit: at(2, 10), CommitsOK: true,
		Pushes:   []time.Time{at(2, 11), time.Date(2026, 11, 30, 9, 0, 0, 0, loc), time.Date(2026, 11, 27, 9, 0, 0, 0, loc)},
		PushesOK: true,
		Builds:   []activity.Build{{At: at(1, 12), Outcome: "success"}, {At: at(2, 12), Outcome: "fail"}},
		BuildsOK: true,
	}
	sn := &snapshot{cfg: config.Config{}, now: now, today: time.Date(2026, 12, 2, 0, 0, 0, 0, loc),
		act: func(string) (activity.Project, bool) { return p, true }}
	got := sn.activityStats(l, "/p")
	if len(got) != 3 {
		t.Fatalf("stats = %+v", got)
	}
	c, ps, b := got[0], got[1], got[2]
	if c.Today != 2 || c.Week != 3 || c.Title != "提交：最近一次 12-02 10:00" {
		t.Errorf("提交 = %+v", c)
	}
	if ps.Today != 1 || ps.Week != 2 {
		t.Errorf("推送按周一起算，上周五的不算: %+v", ps)
	}
	if b.Today != 1 || b.Week != 2 || b.Title != "构建：最近一次 12-02 12:00（失败）" {
		t.Errorf("构建悬停写最近一次和结果: %+v", b)
	}

	p = activity.Project{CommitsOK: true}
	got = sn.activityStats(l, "/p")
	if got[0].Title != "提交：还没有记录" || got[1].OK || got[2].OK || !strings.Contains(got[2].Title, "Cloudflare") {
		t.Errorf("取不到的项要说明原因: %+v", got)
	}

	// 页头汇总按项目页列出的项目加起来：两个项目各一份 p
	p = activity.Project{Commits: []time.Time{at(2, 9), at(1, 15)}, LastCommit: at(2, 9), CommitsOK: true}
	q := activity.Project{Commits: []time.Time{at(2, 11)}, LastCommit: at(2, 11), CommitsOK: true, PushesOK: true}
	sn.act = func(root string) (activity.Project, bool) {
		if root == "/b" {
			return q, true
		}
		return p, true
	}
	done := now.Add(-time.Hour).Unix()
	sn.tasks = []store.Task{{ID: 1, Project: "/a", Status: store.Doing}, {ID: 2, Project: "/b", Status: store.Done, DoneAt: done}, {ID: 3, Project: "/c", Status: store.Doing, Private: true}}
	sum := sn.pulse(l)
	if sum[0].Today != 2 || sum[0].Week != 3 || sum[0].Title != "提交：本周 3 · 最近一次 12-02 11:00" {
		t.Errorf("汇总提交 = %+v", sum[0])
	}
	if !sum[1].OK || sum[2].OK || sum[2].Title != "构建：没连 Cloudflare 构建，或读不到构建记录" {
		t.Errorf("有一个项目取得到就算取得到: %+v", sum[1:])
	}

	foot := pulseGroups(l, sum)
	if len(foot) != 2 || foot[0].Label != "今日" || foot[1].Label != "总计" {
		t.Fatalf("进度页标题下分今日、总计两组: %+v", foot)
	}

	// 简报按那一周算：本周的提交用收集到的，推送、构建按时间筛
	wk := sn.rangePulse(l, Monday(sn.now), Monday(sn.now).AddDate(0, 0, 7))
	if wk == nil || wk.Items[0].N != 3 || wk.Items[0].Title != "提交 3 · 推送 0" || wk.Items[1].OK || wk.Items[1].Title != "构建 —" {
		t.Errorf("本周的次数: %+v", wk)
	}
	gh, cf := foot[0].Items[0], foot[0].Items[1]
	if gh.Key != "pushes" || gh.N != sum[0].Today || gh.Title != "提交 2 · 推送 "+strconv.Itoa(sum[1].Today) {
		t.Errorf("GitHub 图标显示提交数，悬停给提交和推送: %+v", gh)
	}
	if cf.OK || cf.Title != sum[2].Title || foot[1].Items[0].N != sum[0].Total {
		t.Errorf("构建取不到时照旧说明原因，总计组用总数: %+v %+v", cf, foot[1].Items[0])
	}

	// 最近一次构建失败直接显示在今日那组，手机上点不出悬停说明
	p.Builds, p.BuildsOK = []activity.Build{{At: at(1, 12), Outcome: "success"}, {At: at(2, 12), Outcome: "fail"}}, true
	if g := pulseGroups(l, sn.pulse(l)); g[0].Items[1].Alert != "最近一次失败" || g[1].Items[1].Alert != "" {
		t.Errorf("构建失败的提醒: %+v", g)
	}

	sn.act = func(string) (activity.Project, bool) { return activity.Project{}, false }
	if sn.activityStats(l, "/p") != nil {
		t.Error("还没收集到时不显示")
	}
}

func TestBlockedTag(t *testing.T) {
	langs, err := loadLangs()
	if err != nil {
		t.Fatal(err)
	}
	l := langs["zh"]
	cases := []struct {
		w               wait
		tag, kind, more string
	}{
		{wait{Note: "客户确认格式"}, "受阻", "wait", "在等 客户确认格式"},
		{wait{Title: "账号接口"}, "受阻", "wait", "在等 账号接口"},
		{wait{Title: "账号接口", Note: "接口定了再改"}, "受阻", "wait", "在等 账号接口 · 接口定了再改"},
		{wait{Title: "账号接口", Done: true}, "可以继续", "done", "账号接口 已完成"},
	}
	for _, c := range cases {
		tag, kind, more := blockedTag(l, &c.w)
		if tag != c.tag || kind != c.kind || more != c.more {
			t.Errorf("blockedTag(%+v) = %q %q %q", c.w, tag, kind, more)
		}
	}
}

func TestCardTags(t *testing.T) {
	langs, err := loadLangs()
	if err != nil {
		t.Fatal(err)
	}
	l := langs["zh"]
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.Local)
	sn := &snapshot{now: now, today: time.Date(2026, 12, 2, 0, 0, 0, 0, time.Local),
		byID: map[int64]store.Task{1: {ID: 1, Title: "账号接口", Status: store.Doing}, 9: {ID: 9, Title: "不公开的事", Status: store.Doing, Private: true}},
		checks: map[int64][]store.Check{2: {
			{TaskID: 2, Kind: store.CheckReview, Result: store.CheckPass},
			{TaskID: 2, Kind: store.CheckE2E, Result: store.CheckFail, Note: "登录超时"},
		}}}

	c := sn.card(l, store.Task{ID: 2, Status: store.Doing, Stage: store.Commit, WaitTask: 1, WaitNote: "接口定了再改"})
	if c.Stage == nil || *c.Stage != (tagItem{Text: "待提交", Kind: "doing"}) {
		t.Errorf("待提交用进行中的蓝色: %+v", c.Stage)
	}
	if d := sn.card(l, store.Task{ID: 4, Status: store.Doing, Stage: store.Deploy, AutoDone: true}); d.Stage == nil || d.Stage.Kind != "plain" {
		t.Errorf("待上线保持灰色: %+v", d.Stage)
	}
	if c.Blocked == nil || *c.Blocked != (tagItem{Text: "受阻", Kind: "wait"}) || c.WaitMore != "在等 账号接口 · 接口定了再改" || c.Tone != "wait" {
		t.Errorf("受阻标签和说明: %+v %q %q", c.Blocked, c.WaitMore, c.Tone)
	}
	want := []tagItem{{Text: "代码审查通过", Kind: "done"}, {Text: "E2E 没过", Kind: "late", Title: "登录超时"}}
	if !slices.Equal(c.Checks, want) {
		t.Errorf("检查标签: %+v", c.Checks)
	}

	c = sn.card(l, store.Task{ID: 3, Status: store.Doing, Stage: store.Failed, AutoDone: true})
	if c.Stage == nil || *c.Stage != (tagItem{Text: "构建失败", Kind: "late"}) || c.Blocked != nil || c.Checks != nil {
		t.Errorf("构建失败用醒目的颜色，没受阻、没检查就不显示: %+v %+v %+v", c.Stage, c.Blocked, c.Checks)
	}
	if c := sn.card(l, store.Task{ID: 4, Status: store.Doing}); c.Stage != nil || c.Blocked != nil {
		t.Errorf("开发中不显示阶段标签: %+v", c.Stage)
	}
	if c := sn.card(l, store.Task{ID: 5, Status: store.Doing, WaitTask: 9}); c.WaitMore != "在等 一项未公开的工作" {
		t.Errorf("等的是不公开的任务时不露标题: %q", c.WaitMore)
	}
}

func TestColumnMore(t *testing.T) {
	c := column{Step: cardStep, Cards: make([]card, 15)}
	if c.More() != 9 {
		t.Errorf("15 张显示 6 张，藏 9 张: %d", c.More())
	}
	c.Cards = c.Cards[:4]
	if c.More() != 0 {
		t.Errorf("不满 6 张不藏: %d", c.More())
	}
}

func TestSortTasksRecentFirst(t *testing.T) {
	var sn snapshot
	ts := []store.Task{
		{ID: 1, Status: store.Doing, UpdatedAt: 100, Due: "2026-12-01"},
		{ID: 2, Status: store.Planned, UpdatedAt: 500},
		{ID: 3, Status: store.Doing, UpdatedAt: 300},
		{ID: 4, Status: store.Doing, UpdatedAt: 300},
	}
	sn.sortTasks(ts)
	var got []int64
	for _, t := range ts {
		got = append(got, t.ID)
	}
	if want := []int64{4, 3, 1, 2}; !slices.Equal(got, want) {
		t.Errorf("先按状态分组，同组里最近改动的在前，同时改动的新建的在前: %v", got)
	}
}

func TestActivityRootsIncludeCommitRepos(t *testing.T) {
	sn := &snapshot{now: time.Now(), cfg: config.Config{Exclude: []string{"/w/hidden"}},
		tasks: []store.Task{
			{ID: 1, Project: "/w/core", Status: store.Doing},
			{ID: 2, Project: "/w/core", Status: store.Doing, Private: true},
		},
		commitRoots: map[int64][]string{1: {"/w/core", "/w/hidden", "/w/site"}, 2: {"/w/secret"}}}
	if got, want := sn.activityRoots(), []string{"/w/core", "/w/site"}; !slices.Equal(got, want) {
		t.Errorf("算上公开任务挂了提交的其他仓库，隐藏的项目和不公开的任务不算: %v", got)
	}
}
