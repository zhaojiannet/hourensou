package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func gitRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// gitRepo 的 origin 看起来是 GitHub 的 acme/site，推送实际推到本地裸仓库
func gitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	remote, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
	gitRun(t, dir, "init", "-q", "--bare", "-b", "main", remote)
	gitRun(t, dir, "init", "-q", "-b", "main", work)
	gitRun(t, work, "remote", "add", "origin", "https://github.com/acme/site.git")
	gitRun(t, work, "remote", "set-url", "--push", "origin", remote)
	gitRun(t, work, "commit", "-q", "--allow-empty", "-m", "a")
	return work
}

func hasLog(logs []store.Log, status store.Status, text string) bool {
	return slices.ContainsFunc(logs, func(l store.Log) bool { return l.Status == status && l.Text == text })
}

// markDone 模拟 Claude 运行 task add --status done --commit <sha>
func markDone(t *testing.T, e *env, root, sha string) (int64, string) {
	t.Helper()
	done := store.Done
	p := store.Patch{Title: ptrS("改编辑页"), Status: &done, Commits: []string{sha}}
	msg := e.holdDone(p.CommitList(root), &p)
	id, err := e.st.AddTask(root, "s1", p)
	if err != nil {
		t.Fatal(err)
	}
	return id, msg
}

func TestAutoDoneWithoutCloudflare(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	sha := gitRun(t, root, "rev-parse", "HEAD")
	// 任务记在三小时前，推送在两小时前：完成时间要取推送时间，不取 advance 发现的时间
	e.st.Now = func() time.Time { return time.Now().Add(-3 * time.Hour) }
	id, msg := markDone(t, e, root, sha)
	e.st.Now = time.Now
	task, _ := e.st.Task(id)
	if task.Status != store.Doing || !task.AutoDone || task.Stage != store.Push || task.WaitNote != "" || task.StartedAt == 0 ||
		!strings.Contains(msg, "not pushed") {
		t.Fatalf("没推送时应记成进行中·待推送: %+v %q", task, msg)
	}
	col := &activity.Collector{}
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push {
		t.Fatalf("还没推送不该完成: %+v", task)
	}
	pushedAt := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("%d +0000", pushedAt.Unix()))
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, col)
	task, _ = e.st.Task(id)
	if task.Status != store.Done || task.AutoDone || task.Stage != store.Dev || task.WaitNote != "" || task.DoneAt != pushedAt.Unix() {
		t.Fatalf("推送后没连 Cloudflare 的项目应自动完成，完成时间取推送时间 %d: %+v", pushedAt.Unix(), task)
	}
	if logs, _ := e.st.Logs(id); !hasLog(logs, store.Done, "已推送") {
		t.Fatalf("完成记录: %+v", logs)
	}

	// 已经推送、没连 Cloudflare 的，标完成就直接完成
	id2, msg := markDone(t, e, root, sha)
	if task, _ := e.st.Task(id2); task.Status != store.Done || msg != "" {
		t.Fatalf("已上线的直接完成: %+v %q", task, msg)
	}

	// 没挂提交的照原样完成
	done := store.Done
	p := store.Patch{Title: ptrS("改配置"), Status: &done}
	if msg := e.holdDone(nil, &p); msg != "" || *p.Status != store.Done {
		t.Fatalf("没有提交不处理: %q", msg)
	}
}

func TestAutoDoneWithCloudflare(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	sha := gitRun(t, root, "rev-parse", "HEAD")
	gitRun(t, root, "push", "-q", "origin", "main")

	var builds []map[string]any
	// 假的 cf：标准输出只有结果的 JSON
	cf := &activity.Cloudflare{Run: func(_ context.Context, args ...string) ([]byte, error) {
		cmd := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(cmd, "workers list "):
			return json.Marshal([]map[string]any{{"id": "tag1", "name": "site"}})
		case cmd == "builds workers get tag1":
			return json.Marshal(map[string]any{"git_repository": map[string]any{"provider_type": "github", "provider_account_name": "acme", "repo_name": "site"}})
		case strings.HasPrefix(cmd, "builds list --worker tag1 "):
			return json.Marshal(builds)
		}
		return nil, fmt.Errorf("没想到的 cf 命令: %s", cmd)
	}}
	col := &activity.Collector{CF: cf}
	refresh := func() {
		col.Refresh(context.Background(), []string{root}, time.Now().Add(-time.Hour))
		if err := saveWorkers(e.dataDir, col.Workers()); err != nil {
			t.Fatal(err)
		}
	}
	refresh()
	e.st.Now = func() time.Time { return time.Date(2026, 12, 1, 6, 40, 0, 0, time.UTC) }

	id, msg := markDone(t, e, root, sha)
	task, _ := e.st.Task(id)
	if task.Status != store.Doing || task.Stage != store.Deploy || !task.AutoDone || !strings.Contains(msg, "Cloudflare") {
		t.Fatalf("推送了但没构建，应记成进行中·待部署: %+v %q", task, msg)
	}
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Deploy {
		t.Fatalf("没有构建记录不该完成: %+v", task)
	}

	builds = []map[string]any{{"created_on": "2026-12-01T06:50:00Z", "build_outcome": "fail", "build_trigger_metadata": map[string]any{"commit_hash": sha}}}
	refresh()
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Failed || !task.AutoDone {
		t.Fatalf("构建失败应记成失败阶段: %+v", task)
	}

	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "b")
	head := gitRun(t, root, "rev-parse", "HEAD")
	gitRun(t, root, "push", "-q", "origin", "main")
	builds = append(builds, map[string]any{"created_on": "2026-12-01T07:10:00Z", "build_outcome": "success", "build_trigger_metadata": map[string]any{"commit_hash": head}})
	refresh()
	advance(e.st, col)
	task, _ = e.st.Task(id)
	want := time.Date(2026, 12, 1, 7, 10, 0, 0, time.UTC).Unix()
	if task.Status != store.Done || task.DoneAt != want || task.Stage != store.Dev {
		t.Fatalf("包含这个提交的构建成功后应完成，完成时间取构建时间: %+v", task)
	}
	if logs, _ := e.st.Logs(id); !hasLog(logs, store.Done, "Cloudflare 构建成功") {
		t.Fatalf("完成记录: %+v", logs)
	}

	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "c")
	rewritten, _ := markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	gitRun(t, root, "commit", "-q", "--amend", "--allow-empty", "-m", "c2")
	gitRun(t, root, "push", "-q", "origin", "main")
	refresh()
	advance(e.st, col)
	if task, _ := e.st.Task(rewritten); task.Status != store.Doing || task.Stage != store.Deploy {
		t.Fatalf("改写后的提交推送了但没构建，应等构建: %+v", task)
	}
	builds = append(builds, map[string]any{"created_on": "2026-12-01T07:30:00Z", "build_outcome": "success",
		"build_trigger_metadata": map[string]any{"commit_hash": gitRun(t, root, "rev-parse", "HEAD")}})
	refresh()
	advance(e.st, col)
	if task, _ := e.st.Task(rewritten); task.Status != store.Done {
		t.Fatalf("改写后的提交构建成功应完成: %+v", task)
	}
}

func TestManualStatusStopsAutoDone(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	id, _ := markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	doing, verify := store.Doing, store.Verify
	if err := e.st.UpdateTask(id, "s1", store.Patch{Status: &doing, Stage: &verify}); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.AutoDone || task.Stage != store.Verify {
		t.Fatalf("人工改过状态就不再自动完成，阶段按人设的: %+v", task)
	}
}

func TestReopenUnpushedDone(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	sha := gitRun(t, root, "rev-parse", "HEAD")
	done := store.Done
	// 别的会话直接标了完成，没经过 holdDone
	id, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("登录提速"), Status: &done, Commits: []string{sha}})
	if err != nil {
		t.Fatal(err)
	}
	old, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("很久以前的"), Status: &done, Commits: []string{sha},
		At: time.Now().Add(-40 * 24 * time.Hour).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	col := &activity.Collector{}
	advance(e.st, col)
	task, _ := e.st.Task(id)
	if task.Status != store.Doing || !task.AutoDone || task.Stage != store.Push || task.DoneAt != 0 {
		t.Fatalf("提交没推送的已完成任务应改回进行中·待推送: %+v", task)
	}
	if logs, _ := e.st.Logs(id); !hasLog(logs, store.Doing, "有提交还没推送") {
		t.Fatalf("改回进行中的记录: %+v", logs)
	}
	if task, _ := e.st.Task(old); task.Status != store.Done {
		t.Fatalf("30 天前完成的不动: %+v", task)
	}
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Done {
		t.Fatalf("推送后应自动完成: %+v", task)
	}
}

// 任务记在 A 项目、提交在会话改过的 B 仓库：要在 B 里查推送，A 里找不到这个提交不能当成判断不了直接完成
func TestHoldDoneChecksCommitInItsOwnRepo(t *testing.T) {
	e := testEnv(t)
	project, repo := gitRepo(t), gitRepo(t)
	gitRun(t, project, "push", "-q", "origin", "main")
	gitRun(t, repo, "commit", "-q", "--allow-empty", "-m", "b")
	sha := gitRun(t, repo, "rev-parse", "--short", "HEAD")
	done := store.Done
	p := store.Patch{Title: ptrS("报表导出"), Status: &done, Commits: []string{sha}, CommitRoots: map[string]string{sha: repo}}
	msg := e.holdDone(p.CommitList(project), &p)
	id, err := e.st.AddTask(project, "s1", p)
	if err != nil {
		t.Fatal(err)
	}
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push || !strings.Contains(msg, "not pushed") {
		t.Fatalf("B 仓库的提交没推送，应留在进行中·待推送: %+v %q", task, msg)
	}
	col := &activity.Collector{}
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push {
		t.Fatalf("还没推送不该完成: %+v", task)
	}
	gitRun(t, repo, "push", "-q", "origin", "main")
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Done {
		t.Fatalf("B 仓库推送后应自动完成: %+v", task)
	}
}

func TestAutoDoneWithoutRemote(t *testing.T) {
	e := testEnv(t)
	root := t.TempDir()
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "a")
	sha := gitRun(t, root, "rev-parse", "HEAD")
	if id, msg := markDone(t, e, root, sha); msg != "" {
		t.Fatalf("没有远程仓库的照原样完成: #%d %q", id, msg)
	}
	doing, push, auto := store.Doing, store.Push, true
	id, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("x"), Status: &doing, Stage: &push, AutoDone: &auto, Commits: []string{sha}})
	if err != nil {
		t.Fatal(err)
	}
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Done || task.Stage != store.Dev {
		t.Fatalf("判断不了的待推送任务按完成处理: %+v", task)
	}
	if logs, _ := e.st.Logs(id); !strings.HasPrefix(logs[0].Text, "判断不了提交有没有推送：") {
		t.Fatalf("完成记录应写明判断不了: %+v", logs)
	}
}

func TestAutoDoneAfterCommitRewritten(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	old := gitRun(t, root, "rev-parse", "HEAD")
	onlyOld, _ := markDone(t, e, root, old)
	// 改写后旧提交不在任何分支上，但对象还在仓库里，git 查它不报错
	gitRun(t, root, "commit", "-q", "--amend", "--allow-empty", "-m", "a2")
	sha := gitRun(t, root, "rev-parse", "HEAD")
	doing, push, auto := store.Doing, store.Push, true
	both, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("新旧提交都挂着"), Status: &doing, Stage: &push, AutoDone: &auto,
		Commits: []string{old, sha}})
	if err != nil {
		t.Fatal(err)
	}
	marked, msg := markDone(t, e, root, old)
	if !strings.Contains(msg, "not pushed") {
		t.Fatalf("改写后的提交没推送，标完成时应留下: %q", msg)
	}
	ids := []int64{onlyOld, both, marked}
	col := &activity.Collector{}
	advance(e.st, col)
	for _, id := range ids {
		if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push {
			t.Fatalf("改写后的提交还没推送，不该完成: %+v", task)
		}
	}
	if refs, _ := e.st.CommitRefs(both); len(refs) != 1 {
		t.Fatalf("改写后的提交已经挂着，不该再用短提交号挂一遍: %+v", refs)
	}
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, col)
	for _, id := range ids {
		if task, _ := e.st.Task(id); task.Status != store.Done {
			t.Fatalf("改写后的提交推送了应完成，不能一直待推送: %+v", task)
		}
	}
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "b")
	advance(e.st, col)
	for _, id := range ids {
		if task, _ := e.st.Task(id); task.Status != store.Done {
			t.Fatalf("完成之后的新提交跟这个任务无关，不该改回待推送: %+v", task)
		}
	}
}

// 改写在 worktree 的功能分支上，主仓库停在已推送的 main：要等功能分支，不能拿 main 判断
func TestAutoDoneFollowsRewrittenBranch(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	wt := filepath.Join(t.TempDir(), "wt")
	gitRun(t, root, "worktree", "add", "-q", "-b", "feature", wt)
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "f")
	id, _ := markDone(t, e, root, gitRun(t, wt, "rev-parse", "HEAD"))
	col := &activity.Collector{}
	check := func(want store.Status, why string) {
		t.Helper()
		advance(e.st, col)
		if task, _ := e.st.Task(id); task.Status != want {
			t.Fatalf("%s: %+v", why, task)
		}
	}
	gitRun(t, wt, "reset", "-q", "--soft", "HEAD~1")
	check(store.Doing, "撤回提交、还没重新提交，不该完成")
	// 重新提交的作者时间跟原来不同，只能从引用日志里找；发现之前又有了无关的新提交
	t.Setenv("GIT_AUTHOR_DATE", fmt.Sprintf("%d +0000", time.Now().Add(time.Minute).Unix()))
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "f2")
	next := gitRun(t, wt, "rev-parse", "HEAD")
	gitRun(t, wt, "commit", "-q", "--allow-empty", "-m", "无关的新提交")
	check(store.Doing, "改写后的提交还没推送，不该完成")
	refs, err := e.st.CommitRefs(id)
	if err != nil || len(refs) != 1 || !strings.HasPrefix(next, refs[0].SHA) || refs[0].Root != root {
		t.Fatalf("任务应改挂改写后的提交 %s: %+v %v", next, refs, err)
	}
	gitRun(t, wt, "push", "-q", "origin", next+":refs/heads/feature")
	check(store.Done, "改写后的提交推送了就完成，不等之后的新提交")
}

// PR 用 squash 合并、远程分支删掉后，本地分支上的提交不在任何远程分支上，但确实推送过
func TestDoneStaysAfterRemoteBranchDeleted(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	gitRun(t, root, "switch", "-q", "-c", "feature")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "f")
	id, _ := markDone(t, e, root, gitRun(t, root, "rev-parse", "--short", "HEAD"))
	gitRun(t, root, "push", "-q", "origin", "feature")
	col := &activity.Collector{Archive: archive{e.st}}
	col.Refresh(context.Background(), []string{root}, time.Now().Add(-time.Hour))
	advance(e.st, col)
	gitRun(t, root, "push", "-q", "origin", "--delete", "feature")
	if out := gitRun(t, root, "branch", "-r", "--contains", "HEAD"); out != "" {
		t.Fatalf("远程分支应已删掉: %s", out)
	}
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Done {
		t.Fatalf("推送过的不该改回待推送: %+v", task)
	}
	late, msg := markDone(t, e, root, gitRun(t, root, "rev-parse", "--short", "HEAD"))
	if task, _ := e.st.Task(late); task.Status != store.Done || msg != "" {
		t.Fatalf("推送过、远程分支已删，标完成应直接完成: %+v %q", task, msg)
	}
}

// 提交挪到别的分支：原分支退回去了，但内容已经在新分支上推送
func TestAutoDoneAfterCommitMovedToBranch(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "f")
	sha := gitRun(t, root, "rev-parse", "HEAD")
	id, _ := markDone(t, e, root, sha)
	gitRun(t, root, "reset", "-q", "--hard", "HEAD~1")
	gitRun(t, root, "switch", "-q", "-c", "feature")
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("%d +0000", time.Now().Add(time.Minute).Unix()))
	gitRun(t, root, "cherry-pick", "--allow-empty", sha)
	gitRun(t, root, "push", "-q", "origin", "feature")
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Done {
		t.Fatalf("挪到 feature 的提交推送了应完成: %+v", task)
	}
}

// 变基后每个任务还挂着自己的提交，不能都换成分支上最新的那个
func TestRebaseKeepsCommitsApart(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "switch", "-q", "-c", "feature")
	ids := map[string]int64{}
	for _, name := range []string{"f1", "f2"} {
		gitRun(t, root, "commit", "-q", "--allow-empty", "-m", name)
		ids[name], _ = markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	}
	gitRun(t, root, "switch", "-q", "main")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "b")
	gitRun(t, root, "switch", "-q", "feature")
	gitRun(t, root, "rebase", "-q", "--keep-empty", "main")
	advance(e.st, &activity.Collector{})
	for name, id := range ids {
		refs, err := e.st.CommitRefs(id)
		if err != nil || len(refs) != 1 {
			t.Fatalf("%s: %+v %v", name, refs, err)
		}
		if got := gitRun(t, root, "log", "-1", "--format=%s", refs[0].SHA); got != name || gitRun(t, root, "branch", "--contains", refs[0].SHA) == "" {
			t.Fatalf("%s 的任务应挂变基后的 %s，现在是 %s", name, name, got)
		}
	}
}

// 改写历史前留了备份分支：旧提交还在本地分支上，但改写后的已经推送
func TestAutoDoneWhenBackupBranchKeepsOldCommit(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "f")
	old := gitRun(t, root, "rev-parse", "HEAD")
	id, _ := markDone(t, e, root, old)
	gitRun(t, root, "branch", "backup")
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("%d +0000", time.Now().Add(time.Minute).Unix()))
	gitRun(t, root, "commit", "-q", "--amend", "--allow-empty", "--no-edit")
	next := gitRun(t, root, "rev-parse", "HEAD")
	col := &activity.Collector{}
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push {
		t.Fatalf("改写后的提交还没推送，不该完成: %+v", task)
	}
	gitRun(t, root, "push", "-q", "origin", "main")
	// 不经过 advance 换提交、直接标了完成的，也不该被改回待推送
	done := store.Done
	direct, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("直接标完成"), Status: &done, Commits: []string{old}})
	if err != nil {
		t.Fatal(err)
	}
	advance(e.st, col)
	if task, _ := e.st.Task(id); task.Status != store.Done {
		t.Fatalf("改写后的提交推送了应完成，不能被备份分支卡住: %+v", task)
	}
	if refs, err := e.st.CommitRefs(id); err != nil || len(refs) != 1 || !strings.HasPrefix(next, refs[0].SHA) {
		t.Fatalf("任务应改挂改写后的提交 %s: %+v %v", next, refs, err)
	}
	if logs, _ := e.st.Logs(direct); hasLog(logs, store.Doing, "有提交还没推送") {
		t.Fatalf("已推送的不该改回待推送: %+v", logs)
	}
	// 远程分支以后会删掉，到时就找不到推送了的那个，所以直接标完成的也要换
	if refs, err := e.st.CommitRefs(direct); err != nil || len(refs) != 1 || !strings.HasPrefix(next, refs[0].SHA) {
		t.Fatalf("直接标完成的也应改挂 %s: %+v %v", next, refs, err)
	}
}

// 改写时标题也改了，靠改动内容认出是同一个提交
func TestAutoDoneWhenBackedUpCommitReworded(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("f\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "f.txt")
	gitRun(t, root, "commit", "-q", "-m", "f")
	id, _ := markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	gitRun(t, root, "branch", "backup")
	gitRun(t, root, "commit", "-q", "--amend", "-m", "新标题")
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Done {
		t.Fatalf("改了标题的提交推送了应完成: %+v", task)
	}
}

// main 上的提交 cherry-pick 到 feature 先推送了：main 还会推送，任务要等 main 上的那个
func TestCherryPickedCopyDoesNotReplaceCommitAwaitingPush(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	gitRun(t, root, "branch", "feature")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "x")
	sha := gitRun(t, root, "rev-parse", "HEAD")
	id, _ := markDone(t, e, root, sha)
	gitRun(t, root, "switch", "-q", "feature")
	t.Setenv("GIT_COMMITTER_DATE", fmt.Sprintf("%d +0000", time.Now().Add(time.Minute).Unix()))
	gitRun(t, root, "cherry-pick", "--allow-empty", sha)
	gitRun(t, root, "push", "-q", "origin", "feature")
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push {
		t.Fatalf("main 还没推送，不该完成: %+v", task)
	}
	if refs, err := e.st.CommitRefs(id); err != nil || len(refs) != 1 || refs[0].SHA != sha {
		t.Fatalf("任务应还挂 main 上的 %s: %+v %v", sha, refs, err)
	}
}

// 推送之后在本地改写、还没强制推送：新旧提交的提交时间可能相同，远程上的旧提交不能算新提交推送了
func TestRewrittenCommitNotMatchedToItsPushedOldVersion(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	at := fmt.Sprintf("%d +0000", time.Now().Unix())
	t.Setenv("GIT_AUTHOR_DATE", at)
	t.Setenv("GIT_COMMITTER_DATE", at)
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "v")
	gitRun(t, root, "push", "-q", "origin", "main")
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("f\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "f.txt")
	gitRun(t, root, "commit", "-q", "--amend", "--no-edit")
	id, msg := markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push || !strings.Contains(msg, "not pushed") {
		t.Fatalf("改写后的还没推送，不该完成: %+v %q", task, msg)
	}
}

// 同一秒里做的两个提交作者和作者时间都相同，推送了一个不能把另一个也算成推送了
func TestUnpushedCommitNotMatchedToPushedSibling(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	at := fmt.Sprintf("%d +0000", time.Now().Unix())
	t.Setenv("GIT_AUTHOR_DATE", at)
	t.Setenv("GIT_COMMITTER_DATE", at)
	gitRun(t, root, "switch", "-q", "-c", "waiting")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "f1")
	id, _ := markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	gitRun(t, root, "switch", "-q", "main")
	gitRun(t, root, "commit", "-q", "--allow-empty", "-m", "f2")
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, &activity.Collector{})
	if task, _ := e.st.Task(id); task.Status != store.Doing || task.Stage != store.Push {
		t.Fatalf("f1 还没推送，不该完成: %+v", task)
	}
}

func TestCommitStageLeftOnceEverythingPushed(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	doing, commit := store.Doing, store.Commit
	id, err := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("改编辑页"), Status: &doing, Stage: &commit,
		Commits: []string{gitRun(t, root, "rev-parse", "HEAD")}})
	if err != nil {
		t.Fatal(err)
	}
	stage := func() store.Stage {
		advance(e.st, &activity.Collector{})
		task, _ := e.st.Task(id)
		return task.Stage
	}
	if g := stage(); g != store.Commit {
		t.Fatalf("提交还没推送，不改阶段: %q", g)
	}
	gitRun(t, root, "push", "-q", "origin", "main")
	draft := filepath.Join(root, "draft.txt")
	if err := os.WriteFile(draft, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if g := stage(); g != store.Commit {
		t.Fatalf("还有没提交的改动，不改阶段: %q", g)
	}
	if err := os.Remove(draft); err != nil {
		t.Fatal(err)
	}
	side := filepath.Join(t.TempDir(), "side")
	gitRun(t, root, "worktree", "add", "-q", "-b", "side", side)
	if err := os.WriteFile(filepath.Join(side, "draft.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if g := stage(); g != store.Commit {
		t.Fatalf("另一个工作目录里有没提交的改动，不改阶段: %q", g)
	}
	gitRun(t, root, "worktree", "remove", "--force", side)
	loose := filepath.Join(t.TempDir(), "loose")
	gitRun(t, root, "worktree", "add", "-q", "--detach", loose)
	if err := os.WriteFile(filepath.Join(loose, "draft.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if g := stage(); g != store.Verify {
		t.Fatalf("都推送了，只剩临时检出的目录里有改动，应改成待验证: %q", g)
	}
	if task, _ := e.st.Task(id); task.Status != store.Doing {
		t.Fatalf("只改阶段，不标完成: %+v", task)
	}
}

func TestSettledRunsNoProgramFromRepoConfig(t *testing.T) {
	for key, attr := range map[string]string{"core.fsmonitor": "x", "filter.x.clean": "x", "filter.x.process": "x", "filter.x\xff.clean": "x\xff"} {
		t.Run(strconv.QuoteToASCII(key), func(t *testing.T) {
			root := gitRepo(t)
			for name, body := range map[string]string{".gitattributes": "* filter=" + attr + "\n", "a.txt": "a"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			gitRun(t, root, "add", ".")
			gitRun(t, root, "commit", "-q", "-m", "b")
			gitRun(t, root, "push", "-q", "origin", "main")
			if !activity.Settled(root) {
				t.Fatal("没有指定程序时应能判断")
			}
			mark := filepath.Join(t.TempDir(), "ran")
			gitRun(t, root, "config", key, "touch "+mark+"; cat")
			later := time.Now().Add(time.Hour)
			if err := os.Chtimes(filepath.Join(root, "a.txt"), later, later); err != nil {
				t.Fatal(err)
			}
			activity.Settled(root)
			if _, err := os.Stat(mark); err == nil {
				t.Fatal("运行了仓库配置里指定的程序")
			}
			gitRun(t, root, "status", "--porcelain")
			if _, err := os.Stat(mark); err != nil {
				t.Fatal("直接运行 git status 应会触发，否则这个测试测不到东西")
			}
		})
	}
}

func TestSettledRefusesLocalLFSExtension(t *testing.T) {
	root := gitRepo(t)
	gitRun(t, root, "push", "-q", "origin", "main")
	if !activity.Settled(root) {
		t.Fatal("没有扩展配置时应能判断")
	}
	gitRun(t, root, "config", "lfs.extension.x.clean", "cat")
	if activity.Settled(root) {
		t.Fatal("仓库配置里指定了 LFS 扩展程序，不能查")
	}
}
