package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func ptr[T any](v T) *T { return &v }

func TestOpenTwiceKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTask("/p", "s1", Patch{Title: ptr("a")}); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatalf("第二次打开不应该重跑建表: %v", err)
	}
	defer s.Close()
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q, %v; want wal", mode, err)
	}
	ts, err := s.Tasks("")
	if err != nil || len(ts) != 1 {
		t.Fatalf("tasks = %v, %v", ts, err)
	}
}

func TestAddTaskDefaultsAndLogsStatus(t *testing.T) {
	s := open(t)
	id, err := s.AddTask("/p", "s1", Patch{Title: ptr("  笔记导出  "), Log: "开始"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.Task(id)
	if err != nil {
		t.Fatal(err)
	}
	if task.Title != "笔记导出" || task.Status != Planned || task.LastSession != "s1" {
		t.Fatalf("task = %+v", task)
	}
	logs, _ := s.Logs(id)
	if len(logs) != 1 || logs[0].Status != Planned || logs[0].Text != "开始" {
		t.Fatalf("logs = %+v", logs)
	}
}

func TestStatusRules(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }
	id, _ := s.AddTask("/p", "s1", Patch{Title: ptr("t")})
	other, _ := s.AddTask("/p", "s1", Patch{Title: ptr("别的任务")})

	cases := []struct {
		name string
		p    Patch
		want string
	}{
		{"排期要开始日", Patch{Status: ptr(Scheduled)}, "--start"},
		{"取消要原因", Patch{Status: ptr(Cancelled)}, "--reason"},
		{"受阻只配进行中", Patch{WaitNote: ptr("x")}, "--wait-task / --wait only apply to status doing"},
		{"计划中不能设受阻的任务号", Patch{Status: ptr(Planned), WaitTask: ptr(other)}, "only apply to status doing"},
		{"阶段只配进行中", Patch{Stage: ptr(Verify)}, "--stage only applies to status doing"},
		{"不能等自己", Patch{Status: ptr(Doing), WaitTask: ptr(id)}, "itself"},
		{"进度范围", Patch{Progress: ptr(101)}, "progress"},
		{"日期格式", Patch{Due: ptr("12/05")}, "YYYY-MM-DD"},
	}
	for _, c := range cases {
		err := s.UpdateTask(id, "s1", c.p)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want containing %q", c.name, err, c.want)
		}
	}
	if err := s.UpdateTask(id, "s1", Patch{Status: ptr(Doing), WaitTask: ptr(int64(999))}); !errors.Is(err, ErrNotFound) {
		t.Errorf("等不存在的任务: err = %v", err)
	}
	if task, _ := s.Task(id); task.Status != Planned || task.StartedAt != 0 {
		t.Fatalf("报错的修改不该写进去: %+v", task)
	}

	if err := s.UpdateTask(id, "s2", Patch{Status: ptr(Doing)}); err != nil {
		t.Fatalf("进行中不用写受阻原因: %v", err)
	}
	task, _ := s.Task(id)
	if task.StartedAt != now.Unix() || task.LastSession != "s2" || task.Stage != Dev || task.WaitNote != "" {
		t.Fatalf("开始做应记下开始时间和会话: %+v", task)
	}
	now = now.Add(time.Hour)
	if err := s.UpdateTask(id, "s2", Patch{Status: ptr(Done)}); err != nil {
		t.Fatal(err)
	}
	task, _ = s.Task(id)
	if task.DoneAt != now.Unix() || task.Progress != 100 {
		t.Fatalf("完成应记时间、进度 100: %+v", task)
	}
	if err := s.UpdateTask(id, "s2", Patch{Status: ptr(Doing)}); err != nil {
		t.Fatal(err)
	}
	task, _ = s.Task(id)
	if task.DoneAt != 0 || task.StartedAt != now.Add(-time.Hour).Unix() {
		t.Fatalf("重新打开应清掉完成时间、保留最早开始时间: %+v", task)
	}
}

func TestDueChanges(t *testing.T) {
	s := open(t)
	id, _ := s.AddTask("/p", "", Patch{Title: ptr("t"), Due: ptr("2026-11-27")})
	if err := s.UpdateTask(id, "", Patch{Due: ptr("2026-11-28")}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTask(id, "", Patch{Due: ptr("2026-11-28")}); err != nil {
		t.Fatal(err)
	}
	task, _ := s.Task(id)
	if task.DueChanges != 1 || task.DueFirst != "2026-11-27" || task.Due != "2026-11-28" {
		t.Fatalf("task = %+v", task)
	}
	logs, _ := s.Logs(id)
	if len(logs) != 2 || logs[0].Due != "2026-11-28" {
		t.Fatalf("改期应留一条记录，第一次设定不算: %+v", logs)
	}
}

func TestStageAndBlockedClearedWhenLeavingDoing(t *testing.T) {
	s := open(t)
	a, _ := s.AddTask("/p", "", Patch{Title: ptr("a")})
	b, err := s.AddTask("/p", "", Patch{Title: ptr("b"), Status: ptr(Doing), Stage: ptr(Commit), WaitTask: ptr(a), WaitNote: ptr("那边 12-02 开工")})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := s.Task(b)
	if task.WaitTask != a || task.WaitNote == "" || task.Stage != Commit {
		t.Fatalf("task = %+v", task)
	}
	if err := s.UpdateTask(b, "", Patch{WaitTask: ptr(int64(0)), WaitNote: ptr("")}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(b); task.WaitTask != 0 || task.WaitNote != "" || task.Stage != Commit || task.Status != Doing {
		t.Fatalf("解除受阻不动阶段和状态: %+v", task)
	}
	if err := s.UpdateTask(b, "", Patch{WaitNote: ptr("等客户确认")}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTask(b, "", Patch{Status: ptr(Done)}); err != nil {
		t.Fatalf("改成完成时应自动清掉阶段和受阻，不报错: %v", err)
	}
	task, _ = s.Task(b)
	if task.WaitTask != 0 || task.WaitNote != "" || task.Stage != Dev || task.Status != Done {
		t.Fatalf("离开进行中后应清掉阶段和受阻: %+v", task)
	}
	if err := s.UpdateTask(b, "", Patch{Status: ptr(Done), Stage: ptr(Verify)}); err == nil || !strings.Contains(err.Error(), "--stage") {
		t.Fatalf("已完成的任务设阶段应报错: %v", err)
	}
	if err := s.UpdateTask(b, "", Patch{Status: ptr(Doing), Stage: ptr(Verify)}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(b); task.Status != Doing || task.Stage != Verify {
		t.Fatalf("改回进行中时可以同时设阶段: %+v", task)
	}
}

func TestDeleteTaskClearsBlockedOn(t *testing.T) {
	s := open(t)
	a, _ := s.AddTask("/p", "", Patch{Title: ptr("a")})
	b, _ := s.AddTask("/p", "", Patch{Title: ptr("b"), Status: ptr(Doing), WaitTask: ptr(a), WaitNote: ptr("接口定了再改")})
	if err := s.DeleteTask(a); err != nil {
		t.Fatal(err)
	}
	task, _ := s.Task(b)
	if task.WaitTask != 0 || task.WaitNote != "接口定了再改" || task.Status != Doing {
		t.Fatalf("被等的任务删掉后只清掉等哪条，原因留着: %+v", task)
	}
}

func TestFollows(t *testing.T) {
	s := open(t)
	a, _ := s.AddTask("/p", "", Patch{Title: ptr("a"), Status: ptr(Done)})
	b, err := s.AddTask("/p", "", Patch{Title: ptr("b"), Status: ptr(Doing), Follows: ptr(a)})
	if err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(b); task.Follows != a {
		t.Fatalf("新建时记下接着哪条做: %+v", task)
	}
	if err := s.UpdateTask(b, "", Patch{Follows: ptr(int64(999))}); !errors.Is(err, ErrNotFound) {
		t.Errorf("接着的任务要存在: %v", err)
	}
	if err := s.UpdateTask(b, "", Patch{Log: "接着做"}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(b); task.Follows != a {
		t.Errorf("没给 Follows 的更新不动这层关联: %+v", task)
	}

	c, _ := s.AddTask("/p", "", Patch{Title: ptr("c"), Status: ptr(Done)})
	if err := s.MergeTask(a, c); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(b); task.Follows != c {
		t.Errorf("接着的那条并进别的任务后，改成接着合并后那条: %+v", task)
	}
	if err := s.DeleteTask(c); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(b); task.Follows != 0 || task.Status != Doing {
		t.Errorf("接着的那条删掉后只去掉关联: %+v", task)
	}
}

func TestMergeTask(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }
	from, _ := s.AddTask("/p", "s1", Patch{Title: ptr("比较写法"), Status: ptr(Doing), Log: "开始看", Commits: []string{"aaa"}})
	now = now.Add(time.Minute)
	if err := s.UpdateTask(from, "s1", Patch{Status: ptr(Done), Log: "看完两种写法"}); err != nil {
		t.Fatal(err)
	}
	s.SetCheck(Check{TaskID: from, Kind: CheckReview, Result: CheckFail, Note: "旧"})
	now = now.Add(time.Hour)
	into, _ := s.AddTask("/p", "s1", Patch{Title: ptr("写法定稿"), Status: ptr(Doing), Log: "写好初稿", Commits: []string{"aaa", "bbb"}})
	s.SetCheck(Check{TaskID: into, Kind: CheckReview, Result: CheckPass})
	waiting, _ := s.AddTask("/p", "", Patch{Title: ptr("等它"), Status: ptr(Doing), WaitTask: ptr(from)})
	msg, _ := s.AddMessage(Message{TaskID: from, Body: "什么时候好？"})
	other, _ := s.AddTask("/q", "", Patch{Title: ptr("别的项目")})

	if err := s.MergeTask(from, from); err == nil {
		t.Error("不能并进自己")
	}
	if err := s.MergeTask(from, other); err == nil {
		t.Error("不能并进别的项目的任务")
	}
	if err := s.MergeTask(from, into); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(from); !errors.Is(err, ErrNotFound) {
		t.Fatalf("并完原来那条应删掉: %v", err)
	}
	task, _ := s.Task(into)
	if task.Status != Doing || task.StartedAt != time.Date(2026, 12, 3, 9, 0, 0, 0, time.Local).Unix() {
		t.Errorf("状态不变，开始时间取早的: %+v", task)
	}
	logs, _ := s.Logs(into)
	var texts []string
	for _, lg := range logs {
		if lg.Text != "写好初稿" && (lg.Status != "" || lg.Due != "") {
			t.Errorf("挪过来的进展不带原来的状态标记: %+v", lg)
		}
		texts = append(texts, lg.Text)
	}
	if got := strings.Join(texts, "/"); !strings.Contains(got, "开始看") || !strings.Contains(got, "看完两种写法") || !strings.Contains(got, "写好初稿") {
		t.Errorf("两条的进展都应在轨迹里: %v", texts)
	}
	if c, _ := s.Commits(into); len(c) != 2 {
		t.Errorf("提交合并去重: %v", c)
	}
	if ts, _ := s.SessionTasks("s1"); len(ts) != 1 || ts[0].ID != into {
		t.Errorf("会话只挂合并后那条: %+v", ts)
	}
	if cs, _ := s.Checks(); len(cs[into]) != 1 || cs[into][0].Result != CheckPass {
		t.Errorf("同一种检查留新的那次: %+v", cs[into])
	}
	if w, _ := s.Task(waiting); w.WaitTask != into {
		t.Errorf("在等原来那条的改成等合并后那条: %+v", w)
	}
	if m, _ := s.Message(msg); m.TaskID != into {
		t.Errorf("反馈改挂合并后那条: %+v", m)
	}
}

func TestSources(t *testing.T) {
	if got := SplitSources(" 佐藤さん、山田さん, 佐藤さん，，鈴木さん "); !slices.Equal(got, []string{"佐藤さん", "山田さん", "鈴木さん"}) {
		t.Errorf("拆分: %q", got)
	}
	s := open(t)
	a, _ := s.AddTask("/p", "", Patch{Title: ptr("a"), Source: ptr("佐藤さん, 山田さん")})
	b, _ := s.AddTask("/p", "", Patch{Title: ptr("b"), Source: ptr("山田さん")})
	c, _ := s.AddTask("/p", "", Patch{Title: ptr("c"), Source: ptr("山田さんのチーム")})
	if task, _ := s.Task(a); task.Source != "佐藤さん、山田さん" {
		t.Errorf("存的时候统一用「、」: %q", task.Source)
	}
	labels, _ := s.Labels()
	if want := []Label{{"山田さん", 2}, {"佐藤さん", 1}, {"山田さんのチーム", 1}}; !slices.Equal(labels, want) {
		t.Errorf("按人统计: %+v", labels)
	}
	if err := s.RenameSource("佐藤さん", "山田さん"); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(a); task.Source != "山田さん" {
		t.Errorf("改成任务里已有的名字时合成一个: %q", task.Source)
	}
	s.UpdateTask(a, "", Patch{Source: ptr("佐藤さん、山田さん")})
	if err := s.ClearSource("山田さん"); err != nil {
		t.Fatal(err)
	}
	ta, _ := s.Task(a)
	tb, _ := s.Task(b)
	tc, _ := s.Task(c)
	if ta.Source != "佐藤さん" || tb.Source != "" || tc.Source != "山田さんのチーム" {
		t.Errorf("只去掉这个人，名字里含它的别人不动: %q %q %q", ta.Source, tb.Source, tc.Source)
	}
}

func TestDoneSetsStartedAt(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	s.Now = func() time.Time { return now }
	id, _ := s.AddTask("/p", "", Patch{Title: ptr("一段对话里做完的")})
	now = now.Add(time.Hour)
	if err := s.UpdateTask(id, "", Patch{Status: ptr(Done)}); err != nil {
		t.Fatal(err)
	}
	task, _ := s.Task(id)
	if task.StartedAt != now.Unix() || task.DoneAt != now.Unix() {
		t.Fatalf("没经过进行中直接完成，开始时间按完成时算: %+v", task)
	}
	id2, _ := s.AddTask("/p", "", Patch{Title: ptr("直接记成完成"), Status: ptr(Done)})
	if task, _ := s.Task(id2); task.StartedAt != now.Unix() {
		t.Fatalf("新建就是完成也要有开始时间: %+v", task)
	}
}

func TestProgramStageFollowsAutoDone(t *testing.T) {
	s := open(t)
	id, err := s.AddTask("/p", "", Patch{Title: ptr("t"), Status: ptr(Doing), Stage: ptr(Push), AutoDone: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateTask(id, "", Patch{Progress: ptr(90), Stage: ptr(Deploy)}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(id); task.Stage != Deploy || !task.AutoDone {
		t.Fatalf("没改状态时程序阶段和自动完成都留着: %+v", task)
	}
	// 人工把状态再设成进行中：不再自动处理，程序设的阶段没人会改了，回到开发中
	if err := s.UpdateTask(id, "", Patch{Status: ptr(Doing)}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(id); task.Stage != Dev || task.AutoDone || task.Status != Doing {
		t.Fatalf("自动完成清掉后程序阶段应回到开发中: %+v", task)
	}
	if err := s.UpdateTask(id, "", Patch{Stage: ptr(Push)}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(id); task.Stage != Dev {
		t.Fatalf("没有自动完成时不留程序阶段: %+v", task)
	}
	if err := s.UpdateTask(id, "", Patch{Stage: ptr(Commit), AutoDone: ptr(false)}); err != nil {
		t.Fatal(err)
	}
	if task, _ := s.Task(id); task.Stage != Commit {
		t.Fatalf("人设的阶段不受自动完成影响: %+v", task)
	}
}

func TestParseStage(t *testing.T) {
	for in, want := range map[string]Stage{"dev": Dev, "verify": Verify, "commit": Commit} {
		if got, err := ParseStage(in); err != nil || got != want {
			t.Errorf("ParseStage(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "push", "deploy", "failed", "waiting"} {
		if _, err := ParseStage(in); err == nil {
			t.Errorf("ParseStage(%q) 应报错：程序阶段只由程序设", in)
		}
	}
	if _, err := ParseStatus("waiting"); err == nil {
		t.Error("waiting 状态已经没有了，应报错")
	}
}

func TestChecks(t *testing.T) {
	s := open(t)
	a, _ := s.AddTask("/p", "", Patch{Title: ptr("a"), Status: ptr(Doing)})
	b, _ := s.AddTask("/p", "", Patch{Title: ptr("b"), Status: ptr(Doing)})
	for _, c := range []Check{
		{TaskID: a, Kind: CheckE2E, Result: CheckFail, At: 100, Note: "登录页超时"},
		{TaskID: a, Kind: CheckReview, Result: CheckPass, At: 110},
		{TaskID: a, Kind: CheckE2E, Result: CheckPass, At: 120},
		{TaskID: b, Kind: CheckReview, Result: CheckFail},
	} {
		if err := s.SetCheck(c); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []Check{
		{TaskID: a, Kind: "lint", Result: CheckPass},
		{TaskID: a, Kind: CheckReview, Result: "ok"},
	} {
		if err := s.SetCheck(c); err == nil {
			t.Errorf("SetCheck(%+v) 应报错", c)
		}
	}
	cs, err := s.Checks()
	if err != nil {
		t.Fatal(err)
	}
	want := []Check{
		{TaskID: a, Kind: CheckReview, Result: CheckPass, At: 110},
		{TaskID: a, Kind: CheckE2E, Result: CheckPass, At: 120},
	}
	if !slices.Equal(cs[a], want) {
		t.Fatalf("同一种只留最新一次，审查在前: %+v", cs[a])
	}
	if len(cs[b]) != 1 || cs[b][0].At == 0 {
		t.Fatalf("没给时间时记现在: %+v", cs[b])
	}
	if err := s.DeleteTask(a); err != nil {
		t.Fatal(err)
	}
	if cs, _ := s.Checks(); len(cs[a]) != 0 || len(cs[b]) != 1 {
		t.Fatalf("删任务时一并删它的检查: %+v", cs)
	}
}

// 造一个停在版本 5 的库（第 6 条迁移把 waiting 改成 doing），再插入旧模型下的 waiting 任务
func TestMigrateWaitingToDoing(t *testing.T) {
	const before = 5
	path := filepath.Join(t.TempDir(), "t.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:before] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", before)); err != nil {
		t.Fatal(err)
	}
	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	add := func(id int64, status, note string, waitTask any, auto int, startedAt int64) {
		t.Helper()
		mustExec(`INSERT INTO tasks (id, project, title, status, wait_task, wait_note, auto_done, started_at, created_at, updated_at)
VALUES (?, '/p', 't', ?, ?, ?, ?, ?, 50, 50)`, id, status, waitTask, note, auto, startedAt)
	}
	add(1, "doing", "", nil, 0, 10)
	add(2, "waiting", "等推送", nil, 1, 20)
	add(3, "waiting", "Cloudflare 构建失败", nil, 1, 20)
	add(4, "waiting", "等 Cloudflare 构建", nil, 1, 20)
	add(5, "waiting", "等用户确认后提交", nil, 0, 0)
	add(6, "waiting", "接口定了再改", 1, 0, 0)
	add(7, "waiting", "等用户验证", nil, 0, 0)
	add(8, "waiting", "等设计稿", nil, 0, 0)
	add(9, "done", "", nil, 0, 0)
	add(10, "planned", "", nil, 0, 0)
	mustExec(`INSERT INTO task_logs (task_id, at, status) VALUES (5, 150, 'planned'), (5, 200, 'doing'), (5, 300, 'waiting'),
(8, 250, 'waiting'), (9, 400, 'done')`)
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != len(migrations) {
		t.Fatalf("user_version = %d, %v", v, err)
	}
	cases := []struct {
		id        int64
		stage     Stage
		note      string
		waitTask  int64
		startedAt int64
		auto      bool
	}{
		{2, Push, "", 0, 20, true},
		{3, Failed, "", 0, 20, true},
		{4, Deploy, "", 0, 20, true},
		{5, Commit, "", 0, 200, false},
		{6, Dev, "接口定了再改", 1, 50, false},
		{7, Verify, "", 0, 50, false},
		{8, Dev, "等设计稿", 0, 250, false},
	}
	for _, c := range cases {
		task, err := s.Task(c.id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status != Doing || task.Stage != c.stage || task.WaitNote != c.note || task.WaitTask != c.waitTask ||
			task.StartedAt != c.startedAt || task.AutoDone != c.auto {
			t.Errorf("#%d 迁移后 = %+v, want stage=%q note=%q wait_task=%d started_at=%d", c.id, task, c.stage, c.note, c.waitTask, c.startedAt)
		}
	}
	if task, _ := s.Task(1); task.Status != Doing || task.StartedAt != 10 {
		t.Errorf("原本就是进行中的不动: %+v", task)
	}
	if task, _ := s.Task(9); task.StartedAt != 400 {
		t.Errorf("已完成没开始时间的按最早的状态记录补: %+v", task)
	}
	if task, _ := s.Task(10); task.StartedAt != 0 {
		t.Errorf("计划中的不补开始时间: %+v", task)
	}
	logs, _ := s.Logs(5)
	if len(logs) != 3 || logs[0].Status != Doing || logs[1].Status != Doing || logs[2].Status != Planned {
		t.Errorf("waiting 的状态记录应改成 doing: %+v", logs)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM task_logs WHERE status = 'waiting'`).Scan(&n)
	if n != 0 {
		t.Errorf("还剩 %d 条 waiting 记录", n)
	}
	if err := s.SetCheck(Check{TaskID: 5, Kind: CheckReview, Result: CheckPass}); err != nil {
		t.Errorf("迁移后应有 task_checks 表: %v", err)
	}
}

func TestCommitsAndSessions(t *testing.T) {
	s := open(t)
	id, _ := s.AddTask("/p", "s1", Patch{Title: ptr("t"), Commits: []string{"3f9c2ab", " ", "3f9c2ab"}})
	if err := s.UpdateTask(id, "s1", Patch{Commits: []string{"81d04e7"}}); err != nil {
		t.Fatal(err)
	}
	cs, _ := s.Commits(id)
	if len(cs) != 2 || cs[0] != "3f9c2ab" || cs[1] != "81d04e7" {
		t.Fatalf("commits = %v", cs)
	}
}

func TestMessages(t *testing.T) {
	s := open(t)
	if _, err := s.AddMessage(Message{Body: "x", Urgency: "later"}); err == nil {
		t.Fatal("未知紧急程度应报错")
	}
	id, err := s.AddMessage(Message{Body: "按月统计笔记数量", Project: "/p", Urgency: "soon", WantBy: "2026-12-05"})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := s.Pending()
	if len(p) != 1 || p[0].ID != id {
		t.Fatalf("pending = %+v", p)
	}
	if err := s.Ack(id, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack(id, "s2"); err != nil {
		t.Fatal(err)
	}
	m, _ := s.Message(id)
	if m.DeliveredSession != "s1" || m.DeliveredAt == 0 {
		t.Fatalf("第一次确认之后不再改: %+v", m)
	}
	if p, _ := s.Pending(); len(p) != 0 {
		t.Fatalf("确认后不应再待送: %+v", p)
	}
	if err := s.Reply(id, "s1", "  "); err == nil {
		t.Fatal("空回复应报错")
	}
	if err := s.Reply(id, "s1", "收到"); err != nil {
		t.Fatal(err)
	}
	if err := s.Ack(999, "s1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ack 不存在的留言: %v", err)
	}

	id2, _ := s.AddMessage(Message{Body: "直接回复"})
	if err := s.Reply(id2, "s3", "好"); err != nil {
		t.Fatal(err)
	}
	m2, _ := s.Message(id2)
	if m2.DeliveredAt == 0 || m2.RepliedAt == 0 {
		t.Fatalf("回复应同时记成已送达: %+v", m2)
	}
}

func TestProcsAndReplies(t *testing.T) {
	s := open(t)
	if err := s.RegisterProc(100, "Tue Dec 1 10:00:00 2026", "s1", "/p"); err != nil {
		t.Fatal(err)
	}
	// /clear：同一进程换了会话号
	if err := s.RegisterProc(100, "Tue Dec 1 10:00:00 2026", "s2", "/p"); err != nil {
		t.Fatal(err)
	}
	p, ok, _ := s.ProcByPID(100)
	if !ok || p.Session != "s2" {
		t.Fatalf("proc = %+v", p)
	}
	// 进程号被别的进程复用
	if err := s.RegisterProc(100, "Wed Dec 2 09:00:00 2026", "s3", "/q"); err != nil {
		t.Fatal(err)
	}
	p, _, _ = s.ProcByPID(100)
	if p.Session != "s3" || p.Project != "/q" {
		t.Fatalf("proc = %+v", p)
	}

	var n int
	for range 5 {
		n, _ = s.RecordReply("s9", "/p", "reply")
	}
	if n != 5 {
		t.Fatalf("n=%d", n)
	}
	if err := s.PruneRecords(s.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	var left int
	s.db.QueryRow("SELECT COUNT(*) FROM records").Scan(&left)
	if left != 0 {
		t.Fatalf("records left = %d", left)
	}
	projects, _ := s.Projects()
	if !slices.Equal(projects, []string{"/p", "/q"}) {
		t.Fatalf("projects = %v", projects)
	}
}

func TestLinkMessageOnlyWhenUnchanged(t *testing.T) {
	s := open(t)
	a, _ := s.AddTask("/p", "", Patch{Title: ptr("a")})
	b, _ := s.AddTask("/p", "", Patch{Title: ptr("b")})
	add := func(m Message) Message {
		id, _ := s.AddMessage(m)
		got, _ := s.Message(id)
		return got
	}
	free := add(Message{Body: "新需求"})
	manual := add(Message{Body: "人手挂好的", TaskID: a, Project: "/p"})
	edited := add(Message{Body: "原来的内容"})
	// 调模型期间提的人改了项目和内容
	changed := edited
	changed.Body, changed.Project = "改过的内容", "/q"
	if err := s.UpdateMessage(changed, true); err != nil {
		t.Fatal(err)
	}
	for _, m := range []Message{free, manual, edited} {
		if err := s.LinkMessage(m, b, "/p"); err != nil {
			t.Fatal(err)
		}
	}
	if m, _ := s.Message(free.ID); m.TaskID != b || m.Project != "/p" {
		t.Fatalf("没挂任务的应挂上并改项目: %+v", m)
	}
	if m, _ := s.Message(manual.ID); m.TaskID != a {
		t.Fatalf("已经挂了任务的不该被自动关联改掉: %+v", m)
	}
	if m, _ := s.Message(edited.ID); m.TaskID != 0 || m.Project != "/q" {
		t.Fatalf("读出来以后又改过的反馈不该按旧内容挂: %+v", m)
	}
}

func TestLatestMessageAtCountsNewMessagesAndReplies(t *testing.T) {
	s := open(t)
	if got, _, err := s.LatestMessageAt(); err != nil || got != 0 {
		t.Fatalf("没有反馈时 = %d, %v; want 0", got, err)
	}
	now := time.Unix(1000, 0)
	s.Now = func() time.Time { return now }
	a, _ := s.AddMessage(Message{Body: "a"})
	now = time.Unix(2000, 0)
	s.AddMessage(Message{Body: "b"})
	if got, _, _ := s.LatestMessageAt(); got != 2000 {
		t.Fatalf("新增反馈后 = %d, want 2000", got)
	}
	now = time.Unix(3000, 0)
	if err := s.Reply(a, "s1", "好"); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.LatestMessageAt(); got != 3000 {
		t.Fatalf("旧反馈收到回复后 = %d, want 3000", got)
	}
}

func TestLastUpdateIgnoresHidden(t *testing.T) {
	s := open(t)
	now := time.Unix(1000, 0)
	s.Now = func() time.Time { return now }
	s.AddTask("/p", "", Patch{Title: ptr("公开")})
	now = time.Unix(2000, 0)
	s.AddTask("/p", "", Patch{Title: ptr("不公开"), Private: ptr(true)})
	now = time.Unix(3000, 0)
	s.AddTask("/hidden", "", Patch{Title: ptr("隐藏的项目")})
	if got, err := s.LastUpdate([]string{"/hidden"}); err != nil || got != 1000 {
		t.Fatalf("LastUpdate = %d, %v; want 1000", got, err)
	}
	if got, _ := s.LastUpdate(nil); got != 3000 {
		t.Fatalf("没有排除项目时 LastUpdate = %d, want 3000", got)
	}
}

func TestOnBackdates(t *testing.T) {
	s := open(t)
	now := time.Date(2026, 12, 1, 15, 30, 0, 0, time.Local)
	s.Now = func() time.Time { return now }
	id, err := s.AddTask("/p", "", Patch{Title: ptr("前几天做的"), Status: ptr(Done), Log: "补录", On: "2026-11-27"})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := s.Task(id)
	want := time.Date(2026, 11, 27, 15, 30, 0, 0, time.Local).Unix()
	if task.CreatedAt != want || task.DoneAt != want || task.UpdatedAt != now.Unix() {
		t.Fatalf("事情记在那一天，更新时间是现在: %+v", task)
	}
	logs, _ := s.Logs(id)
	if logs[0].At != want {
		t.Fatalf("记录时间 = %d, want %d", logs[0].At, want)
	}
	if _, err := s.AddTask("/p", "", Patch{Title: ptr("x"), On: "2026-12-02"}); err == nil || !strings.Contains(err.Error(), "future") {
		t.Fatalf("将来的日期应报错: %v", err)
	}
	if _, err := s.AddTask("/p", "", Patch{Title: ptr("x"), On: "11/27"}); err == nil {
		t.Fatal("日期格式不对应报错")
	}
}

func TestUnreplied(t *testing.T) {
	s := open(t)
	task, err := s.AddTask("/p", "s1", Patch{Title: ptr("笔记导出")})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := s.AddMessage(Message{Body: "进度怎样", TaskID: task})
	b, _ := s.AddMessage(Message{Body: "顺便改下格式", TaskID: task})
	s.AddMessage(Message{Body: "新需求", Project: "/p"})
	if err := s.Ack(b, "s1"); err != nil {
		t.Fatal(err)
	}
	got, err := s.Unreplied()
	if err != nil || got[task] != 2 || len(got) != 1 {
		t.Fatalf("已送达没回复的也算，没挂任务的不算: %v %v", got, err)
	}
	if err := s.Reply(a, "s1", "今天上线"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Unreplied(); got[task] != 1 {
		t.Fatalf("回复后少一条: %v", got)
	}
}

func TestDeleteProject(t *testing.T) {
	s := open(t)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.Local)
	gone, _ := s.AddTask("/x", "s1", Patch{Title: ptr("要删的"), Status: ptr(Doing), Commits: []string{"abc"}, Log: "开始"})
	keep, _ := s.AddTask("/k", "s2", Patch{Title: ptr("留着的"), Status: ptr(Doing), WaitTask: ptr(gone), WaitNote: ptr("等它")})
	for _, p := range []string{"/x", "/k"} {
		if _, err := s.RecordReply("s"+map[string]string{"/x": "1", "/k": "2"}[p], p, "回复"); err != nil {
			t.Fatal(err)
		}
		if err := s.SavePushes(p, map[string]time.Time{"abc": at}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveBuilds(p, []BuildRec{{ID: "b", At: at, Outcome: "success"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetCheck(Check{TaskID: gone, Kind: CheckReview, Result: CheckPass, At: at.Unix()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMessage(Message{TaskID: gone, Body: "挂任务的留言"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMessage(Message{Project: "/x", Body: "按项目的留言"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddMessage(Message{Project: "/k", Body: "别的项目的留言"}); err != nil {
		t.Fatal(err)
	}

	if err := s.DeleteProject("/x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Task(gone); err == nil {
		t.Error("任务应删掉")
	}
	if ps, _ := s.Projects(); !slices.Equal(ps, []string{"/k"}) {
		t.Errorf("会话也要删，项目列表只剩 /k: %v", ps)
	}
	if ms, _ := s.Messages(10); len(ms) != 1 || ms[0].Project != "/k" {
		t.Errorf("挂任务的和按项目的留言都删，别的项目的留着: %+v", ms)
	}
	if ps, _ := s.Pushes("/x"); len(ps) != 0 {
		t.Errorf("推送记录应删掉: %v", ps)
	}
	if bs, _ := s.Builds("/x"); len(bs) != 0 {
		t.Errorf("构建记录应删掉: %v", bs)
	}
	if cs, _ := s.Checks(); len(cs[gone]) != 0 {
		t.Errorf("检查结果应删掉: %v", cs)
	}
	k, err := s.Task(keep)
	if err != nil || k.WaitTask != 0 || k.WaitNote != "等它" {
		t.Errorf("别的项目的任务留着，只清掉等哪条: %+v %v", k, err)
	}
	if ps, _ := s.Pushes("/k"); len(ps) != 1 {
		t.Errorf("别的项目的推送留着: %v", ps)
	}
}

func TestDoneSince(t *testing.T) {
	loc := time.FixedZone("JST", 9*3600)
	now := time.Date(2026, 12, 2, 18, 30, 0, 0, loc)
	if got, want := DoneSince(now), time.Date(2026, 11, 2, 0, 0, 0, 0, loc).Unix(); got != want {
		t.Errorf("DoneSince = %v, want %v（当天 0 点往前推 %d 天）", time.Unix(got, 0).In(loc), time.Unix(want, 0).In(loc), DoneDays)
	}
}

func TestMigrateDropsMonitorColumns(t *testing.T) {
	const before = 7
	path := filepath.Join(t.TempDir(), "t.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:before] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", before)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO messages (body, created_at, notified_session) VALUES ('留着', 1, 's1')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, q := range []string{`SELECT notified_session FROM messages`, `SELECT monitor_at FROM claude_procs`} {
		if _, err := s.db.Exec(q); err == nil {
			t.Errorf("迁移后列应已删除：%s", q)
		}
	}
	if ms, err := s.Messages(10); err != nil || len(ms) != 1 || ms[0].Body != "留着" {
		t.Errorf("删列不应丢反馈: %v %+v", err, ms)
	}
}

func TestMigrateMergesRequester(t *testing.T) {
	const before = 9
	path := filepath.Join(t.TempDir(), "t.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:before] {
		if _, err := db.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", before)); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]string{{"内部反馈", "山田"}, {"", "山田"}, {"客户反馈", ""}, {"", ""}} {
		if _, err := db.Exec(`INSERT INTO tasks (project, title, status, source, requester, created_at, updated_at) VALUES ('/p', 't', 'doing', ?, ?, 1, 1)`, r[0], r[1]); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(`SELECT requester FROM tasks`); err == nil {
		t.Error("迁移后提出人这一列应已删除")
	}
	ts, err := s.Tasks("/p")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, t := range ts {
		got = append(got, t.Source)
	}
	slices.Sort(got)
	if want := []string{"", "内部反馈 · 山田", "客户反馈", "山田"}; !slices.Equal(got, want) {
		t.Errorf("提出人并进来源: %q", got)
	}
}

func TestVisitors(t *testing.T) {
	s := open(t)
	for _, v := range []Visit{
		{At: 100, IP: "192.0.2.20", Path: "/zh/", UA: "a"},
		{At: 200, IP: "192.0.2.30", Path: "/ja/", UA: "b"},
		{At: 300, IP: "192.0.2.20", Path: "/zh/week", UA: "c"},
	} {
		if err := s.AddVisit(v); err != nil {
			t.Fatal(err)
		}
	}
	vs, err := s.Visitors()
	if err != nil {
		t.Fatal(err)
	}
	if len(vs) != 2 || vs[0].Last != (Visit{At: 300, IP: "192.0.2.20", Path: "/zh/week", UA: "c"}) || vs[0].N != 2 || vs[1].Last.IP != "192.0.2.30" || vs[1].N != 1 {
		t.Errorf("每个 IP 一行，带最近一次和次数，最近的在前: %+v", vs)
	}
	if log, _ := s.Visits("", 2, 0); len(log) != 2 || log[0].At != 300 || log[1].At != 200 {
		t.Errorf("访问记录按时间倒序、取最近几条: %+v", log)
	}
	if log, _ := s.Visits("", 2, 2); len(log) != 1 || log[0].At != 100 {
		t.Errorf("翻到下一页: %+v", log)
	}
	if log, _ := s.Visits("192.0.2.20", 10, 0); len(log) != 2 || log[0].At != 300 || log[1].At != 100 {
		t.Errorf("只看一个 IP: %+v", log)
	}
	if n, _ := s.CountVisits(""); n != 3 {
		t.Errorf("总条数: %d", n)
	}
	if n, _ := s.CountVisits("192.0.2.30"); n != 1 {
		t.Errorf("一个 IP 的条数: %d", n)
	}
}

func TestWorkloads(t *testing.T) {
	s := open(t)
	a, _ := s.AddTask("/p", "s1", Patch{Title: ptr("a"), Status: ptr(Doing), Log: "开始", Commits: []string{"aaa", "bbb"}})
	s.UpdateTask(a, "s1", Patch{Status: ptr(Done)})
	s.AddTask("/p", "s1", Patch{Title: ptr("还没动")})
	pend, err := s.PendingCommits()
	if err != nil || len(pend) != 2 || pend[0] != (PendingCommit{a, "/p", "aaa"}) {
		t.Fatalf("两个提交都还没统计: %+v %v", pend, err)
	}
	s.SetCommitLines(a, "aaa", 120)
	s.SetCommitLines(a, "bbb", NoLines)
	if pend, _ := s.PendingCommits(); len(pend) != 0 {
		t.Fatalf("找不到的提交也算统计过，不再去找: %+v", pend)
	}
	w, err := s.Workloads()
	if err != nil || len(w) != 1 || w[a] != (Workload{Logs: 1, Lines: 120}) {
		t.Fatalf("只数有内容的进展，找不到的提交不算行数，没有痕迹的任务不列: %+v %v", w, err)
	}
	b, _ := s.AddTask("/p", "s1", Patch{Title: ptr("b"), Log: "接着做"})
	if err := s.MergeTask(a, b); err != nil {
		t.Fatal(err)
	}
	if w, _ := s.Workloads(); w[b] != (Workload{Logs: 2, Lines: 120}) {
		t.Fatalf("合并后行数跟着过去: %+v", w[b])
	}
}

func TestSetLoadAcceptsOneToSix(t *testing.T) {
	s := open(t)
	id, err := s.AddTask("/p", "s1", Patch{Title: ptr("A")})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetLoad(id, 6, 1); err != nil {
		t.Fatalf("6 级是最高级，应能存: %v", err)
	}
	for _, l := range []int{0, 7} {
		if err := s.SetLoad(id, l, 1); err == nil {
			t.Fatalf("%d 级超出 1–6，应拒绝", l)
		}
	}
}

func files(imgs []Image) []string {
	var out []string
	for _, img := range imgs {
		out = append(out, img.File)
	}
	return out
}

func TestMessageImagesKeepOrderAndDropDuplicates(t *testing.T) {
	s := open(t)
	id, err := s.AddMessage(Message{Body: "截图里按钮错位", Images: []Image{{File: "b.png"}, {File: "a.png"}, {File: "b.png"}}})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := s.Message(id)
	if got := files(m.Images); !slices.Equal(got, []string{"b.png", "a.png"}) {
		t.Fatalf("图片 = %v，应按贴上的先后、重复的只留一张", got)
	}
	m.Images = []Image{{File: "a.png"}, {File: "c.png"}}
	if err := s.UpdateMessage(m, false); err != nil {
		t.Fatal(err)
	}
	m, _ = s.Message(id)
	if got := files(m.Images); !slices.Equal(got, []string{"a.png", "c.png"}) {
		t.Fatalf("改完后图片 = %v", got)
	}
	if ps, _ := s.Pending(); len(ps) != 1 || len(ps[0].Images) != 2 {
		t.Fatalf("列表里的反馈也要带上图片: %+v", ps)
	}
	if err := s.DeleteMessage(id, false); err != nil {
		t.Fatal(err)
	}
	if used, _ := s.ImageFiles(); len(used) != 0 {
		t.Fatalf("删了反馈，图片记录应跟着删: %v", used)
	}
}

func TestClearDoneImagesOnlyAfterTaskDoneLongEnough(t *testing.T) {
	s := open(t)
	now := time.Unix(1000, 0)
	s.Now = func() time.Time { return now }
	oldDone, _ := s.AddTask("/p", "s1", Patch{Title: ptr("早就做完")})
	newDone, _ := s.AddTask("/p", "s1", Patch{Title: ptr("刚做完")})
	doneFirst, _ := s.AddTask("/p", "s1", Patch{Title: ptr("先做完再收到反馈")})
	doing, _ := s.AddTask("/p", "s1", Patch{Title: ptr("还在做")})
	s.UpdateTask(doneFirst, "s1", Patch{Status: ptr(Done)})
	now = time.Unix(2000, 0)
	add := func(task int64, file string) int64 {
		id, err := s.AddMessage(Message{TaskID: task, Project: "/p", Body: "看图", Images: []Image{{File: file}, {File: "shared.png"}}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a := add(oldDone, "old.png")
	add(newDone, "new.png")
	add(doneFirst, "first.png")
	add(doing, "open.png")
	now = time.Unix(3000, 0)
	s.UpdateTask(oldDone, "s1", Patch{Status: ptr(Done)})
	now = time.Unix(5000, 0)
	s.UpdateTask(newDone, "s1", Patch{Status: ptr(Done)})

	n, err := s.ClearDoneImages(4000)
	if err != nil || n != 2 {
		t.Fatalf("清理了 %d 张, %v；只该清 4000 之前完成的那条反馈的 2 张", n, err)
	}
	used, _ := s.ImageFiles()
	if want := []string{"first.png", "new.png", "open.png", "shared.png"}; !slices.Equal(used, want) {
		t.Fatalf("还在用的 = %v, want %v（别的反馈还在用 shared.png）", used, want)
	}
	m, _ := s.Message(a)
	if len(m.Images) != 2 || m.Images[0].ClearedAt == 0 {
		t.Fatalf("清理后记录要留着、标上清理时间: %+v", m.Images)
	}
	m.Images = []Image{{File: "added.png"}}
	if err := s.UpdateMessage(m, false); err != nil {
		t.Fatal(err)
	}
	m, _ = s.Message(a)
	if got := files(m.Images); !slices.Equal(got, []string{"old.png", "shared.png", "added.png"}) || m.Images[2].ClearedAt != 0 {
		t.Fatalf("改反馈不动已清理的记录: %+v", m.Images)
	}
}
