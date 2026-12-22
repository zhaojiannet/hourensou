package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/store"
)

type fakeCF struct {
	builds []map[string]any
	fail   bool
}

func (f *fakeCF) run(_ context.Context, a ...string) ([]byte, error) {
	if f.fail {
		return nil, errors.New("cf: network unreachable")
	}
	switch c := strings.Join(a, " "); {
	case strings.HasPrefix(c, "workers list"):
		return json.Marshal([]map[string]any{{"id": "t1"}})
	case strings.HasPrefix(c, "builds workers get"):
		return json.Marshal(map[string]any{"git_repository": map[string]any{"provider_type": "github",
			"provider_account_name": "acme", "repo_name": "site", "branch": "main"}})
	}
	return json.Marshal(f.builds)
}

func (f *fakeCF) add(sha, outcome, branch string) {
	at := time.Now().Add(time.Duration(len(f.builds)) * time.Second)
	f.builds = append(f.builds, map[string]any{"build_uuid": sha + outcome, "created_on": at.UTC().Format(time.RFC3339),
		"build_outcome": outcome, "build_trigger_metadata": map[string]any{"commit_hash": sha, "branch": branch}})
}

func cloudEnv(t *testing.T) (*env, string, *fakeCF, *activity.Collector, func()) {
	t.Helper()
	e, root, f := testEnv(t), gitRepo(t), &fakeCF{}
	gitRun(t, root, "push", "-q", "origin", "main")
	col := &activity.Collector{CF: &activity.Cloudflare{Run: f.run}, Archive: archive{e.st}}
	refresh := func() {
		col.Refresh(context.Background(), []string{root}, time.Now().Add(-time.Hour))
		if w := col.Workers(); w != nil {
			saveWorkers(e.dataDir, w)
		}
	}
	refresh()
	return e, root, f, col, refresh
}

func commitFile(t *testing.T, root, name string) string {
	t.Helper()
	os.WriteFile(filepath.Join(root, name), []byte(name), 0o600)
	gitRun(t, root, "add", name)
	gitRun(t, root, "commit", "-q", "-m", name)
	return gitRun(t, root, "rev-parse", "HEAD")
}

func TestRestartWhileCloudflareFailsKeepsWaiting(t *testing.T) {
	e, root, f, _, _ := cloudEnv(t)
	id, _ := markDone(t, e, root, gitRun(t, root, "rev-parse", "HEAD"))
	f.fail = true
	col := &activity.Collector{CF: &activity.Cloudflare{Run: f.run}, Archive: archive{e.st}}
	col.SeedWorkers(loadWorkers(e.dataDir))
	col.Refresh(context.Background(), []string{root}, time.Now())
	advance(e.st, col)
	if tk, _ := e.st.Task(id); tk.Status != store.Doing || tk.Stage != store.Deploy {
		t.Fatalf("重启后查构建失败，不能当成已上线: %+v", tk)
	}
}

func TestPreviewBuildIsNotLive(t *testing.T) {
	e, root, f, col, refresh := cloudEnv(t)
	gitRun(t, root, "switch", "-q", "-c", "feature")
	sha := commitFile(t, root, "f")
	gitRun(t, root, "push", "-q", "origin", "feature")
	id, _ := markDone(t, e, root, sha)
	f.add(sha, "success", "feature")
	refresh()
	advance(e.st, col)
	if tk, _ := e.st.Task(id); tk.Status != store.Doing {
		t.Fatalf("只构建了预览，还没上线: %+v", tk)
	}
	gitRun(t, root, "switch", "-q", "main")
	gitRun(t, root, "merge", "-q", "feature")
	gitRun(t, root, "push", "-q", "origin", "main")
	f.add(sha, "success", "main")
	refresh()
	advance(e.st, col)
	if tk, _ := e.st.Task(id); tk.Status != store.Done {
		t.Fatalf("上线分支构建成功后应完成: %+v", tk)
	}
}

func TestFailedBuildAfterDoneReopens(t *testing.T) {
	e, root, f, col, refresh := cloudEnv(t)
	first := gitRun(t, root, "rev-parse", "HEAD")
	id, _ := markDone(t, e, root, first)
	f.add(first, "success", "main")
	refresh()
	advance(e.st, col)
	other, _ := markDone(t, e, root, first)
	advance(e.st, col)
	next := commitFile(t, root, "g")
	gitRun(t, root, "push", "-q", "origin", "main")
	e.st.UpdateTask(id, "s1", store.Patch{Commits: []string{next}, Log: "再调一下"})
	f.add(next, "fail", "main")
	refresh()
	advance(e.st, col)
	if tk, _ := e.st.Task(id); tk.Status != store.Doing || tk.Stage != store.Failed {
		t.Fatalf("接着改的提交构建失败，应改回进行中: %+v", tk)
	}
	if tk, _ := e.st.Task(other); tk.Status != store.Done {
		t.Fatalf("提交早就上线的任务不受影响: %+v", tk)
	}
	f.add(next, "success", "main")
	refresh()
	advance(e.st, col)
	if tk, _ := e.st.Task(id); tk.Status != store.Done {
		t.Fatalf("构建好了再完成: %+v", tk)
	}
}

func TestCommitStageFollowsAmendedCommit(t *testing.T) {
	e, root, _, col, _ := cloudEnv(t)
	stage := store.Commit
	id, _ := e.st.AddTask(root, "s1", store.Patch{Title: ptrS("改首页"), Status: ptrSt(store.Doing), Stage: &stage,
		Commits: []string{commitFile(t, root, "g")}})
	gitRun(t, root, "commit", "-q", "--amend", "-m", "g2")
	gitRun(t, root, "push", "-q", "origin", "main")
	advance(e.st, col)
	if tk, _ := e.st.Task(id); tk.Stage != store.Verify {
		t.Fatalf("改写后推送了，应离开待提交: %+v", tk)
	}
}
