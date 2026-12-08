package activity

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func run(t *testing.T, dir string, args ...string) string {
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

// newRepo 建一个工作仓库，origin 的地址看起来是 GitHub，推送实际推到本地的裸仓库。
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	remote, work := filepath.Join(dir, "remote.git"), filepath.Join(dir, "work")
	run(t, dir, "init", "-q", "--bare", "-b", "main", remote)
	run(t, dir, "init", "-q", "-b", "main", work)
	run(t, work, "remote", "add", "origin", "https://github.com/Acme/Site.git")
	run(t, work, "remote", "set-url", "--push", "origin", remote)
	return work
}

func commit(t *testing.T, repo, msg string) string {
	t.Helper()
	run(t, repo, "commit", "-q", "--allow-empty", "-m", msg)
	return run(t, repo, "rev-parse", "HEAD")
}

func TestGit(t *testing.T) {
	repo := newRepo(t)
	a := commit(t, repo, "a")
	if ok, err := Pushed(repo, a); err != nil || ok {
		t.Fatalf("没推送: %v %v", ok, err)
	}
	if p, err := LocalPushes(repo); err != nil || len(p) != 0 {
		t.Fatalf("还没推送过: %v %v", p, err)
	}
	run(t, repo, "push", "-q", "origin", "main")
	if ok, err := Pushed(repo, a); err != nil || !ok {
		t.Fatalf("推送后应为已推送: %v %v", ok, err)
	}
	if p, err := LocalPushes(repo); err != nil || len(p) != 1 || p[a].IsZero() {
		t.Fatalf("本机推送记录按提交哈希记一条: %v %v", p, err)
	}
	b := commit(t, repo, "b")
	if !Contains(repo, a, b) || Contains(repo, b, a) {
		t.Fatal("b 包含 a，反过来不包含")
	}
	if _, err := Pushed(repo, "0000000"); err == nil {
		t.Fatal("不存在的提交应报错")
	}
	local := t.TempDir()
	run(t, local, "init", "-q")
	c := commit(t, local, "x")
	if _, err := Pushed(local, c); err == nil {
		t.Fatal("没有远程仓库时应报错，不能当成没推送")
	}
	times, last, err := CommitTimes(repo, time.Now().Add(-time.Hour))
	if err != nil || len(times) != 2 || last.IsZero() {
		t.Fatalf("提交时间: %v %v %v", times, last, err)
	}
	if times, _, _ := CommitTimes(repo, time.Now().Add(time.Hour)); len(times) != 0 {
		t.Fatalf("since 之后没有提交: %v", times)
	}
	if r, err := GitHubRepo(repo); err != nil || r != "acme/site" {
		t.Fatalf("GitHubRepo = %q %v", r, err)
	}
}

func TestCommitLines(t *testing.T) {
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, "a.go"), []byte(strings.Repeat("x\n", 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "add", ".")
	a := commit(t, repo, "a")
	if n, err := CommitLines(repo, a); err != nil || n != 40 {
		t.Fatalf("新增 40 行: %d %v", n, err)
	}
	if _, err := CommitLines(t.TempDir(), a); err == nil {
		t.Fatal("不在这个仓库里的提交应报错")
	}
	out := filepath.Join(t.TempDir(), "x")
	if _, err := CommitLines(repo, "--output="+out); err == nil {
		t.Fatal("不是提交号的参数应报错")
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("不能被 git 当成参数执行")
	}
	blob := run(t, repo, "rev-parse", a+":a.go")
	if err := os.Remove(filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := CommitLines(repo, a); !errors.Is(err, ErrNoContent) {
		t.Fatalf("提交在、文件内容不在本机，以后还能再算: %v", err)
	}
}

func TestNumstatLinesSkipsGeneratedAndHalvesDeletes(t *testing.T) {
	out := strings.Join([]string{
		"10\t20\tsrc/a.go",
		"-\t-\tlogo.png",
		"500\t0\tgo.sum",
		"300\t0\tweb/node_modules/x/index.js",
		"200\t0\tassets/app.min.js",
		"5000\t0\tinternal/web/assets/app.css",
	}, "\n")
	if n := numstatLines(out); n != 10+10+fileLineCap {
		t.Fatalf("删除算一半、生成文件不算、单个文件封顶: %d", n)
	}
}

func TestPushedAt(t *testing.T) {
	repo := newRepo(t)
	a := commit(t, repo, "a")
	if got := PushedAt(repo, []string{a}); !got.IsZero() {
		t.Fatalf("还没推送应返回零值: %v", got)
	}
	// 引用日志的时间取 GIT_COMMITTER_DATE，两次推送拨开一小时，免得落在同一秒
	first, second := time.Unix(1764550000, 0), time.Unix(1764553600, 0)
	t.Setenv("GIT_COMMITTER_DATE", strconv.FormatInt(first.Unix(), 10)+" +0000")
	run(t, repo, "push", "-q", "origin", "main")
	b := commit(t, repo, "b")
	t.Setenv("GIT_COMMITTER_DATE", strconv.FormatInt(second.Unix(), 10)+" +0000")
	run(t, repo, "push", "-q", "origin", "main")
	c := commit(t, repo, "c")

	if got := PushedAt(repo, []string{a}); !got.Equal(first) {
		t.Fatalf("a 第一次推送就上去了: %v, want %v", got, first)
	}
	if got := PushedAt(repo, []string{a, b}); !got.Equal(second) {
		t.Fatalf("a、b 都上去的是第二次推送: %v, want %v", got, second)
	}
	if got := PushedAt(repo, []string{b, c}); !got.IsZero() {
		t.Fatalf("c 没推送应返回零值: %v", got)
	}
	if got := PushedAt(repo, nil); !got.IsZero() {
		t.Fatalf("没有提交应返回零值: %v", got)
	}
}

func TestGitHubPushes(t *testing.T) {
	var calls []string
	gh := func(args ...string) ([]byte, error) {
		calls = append(calls, strings.Join(args, " "))
		// gh 按 --jq 处理后的输出
		return []byte("aaa 2026-12-01T03:15:11Z\nbbb 2026-11-30T09:00:00Z\naaa 2026-12-01T04:00:00Z\n"), nil
	}
	got, err := GitHubPushes(gh, "acme/site", true)
	if err != nil || len(got) != 2 || got["aaa"].Hour() != 3 {
		t.Fatalf("推送 = %v %v", got, err)
	}
	if !strings.HasPrefix(calls[0], "api --paginate repos/acme/site/activity?per_page=100 --jq ") {
		t.Fatalf("补全历史要翻完所有页: %v", calls)
	}
	GitHubPushes(gh, "acme/site", false)
	if strings.Contains(calls[1], "--paginate") {
		t.Fatalf("平时只取一页: %v", calls[1])
	}
}

// memArchive 是测试用的存档
type memArchive struct {
	pushes map[string]map[string]time.Time
	builds map[string]map[string]Build
}

func (m *memArchive) SavePushes(root string, p map[string]time.Time) error {
	if m.pushes[root] == nil {
		m.pushes[root] = map[string]time.Time{}
	}
	maps.Copy(m.pushes[root], p)
	return nil
}

func (m *memArchive) Pushes(root string) ([]time.Time, error) {
	return slices.Collect(maps.Values(m.pushes[root])), nil
}

func (m *memArchive) SaveBuilds(root string, bs []Build) error {
	if m.builds[root] == nil {
		m.builds[root] = map[string]Build{}
	}
	for _, b := range bs {
		m.builds[root][b.ID] = b
	}
	return nil
}

func (m *memArchive) Builds(root string) ([]Build, error) {
	return slices.Collect(maps.Values(m.builds[root])), nil
}

func TestCollectorArchive(t *testing.T) {
	root := t.TempDir()
	run(t, root, "init", "-q", "-b", "main")
	run(t, root, "commit", "-q", "--allow-empty", "-m", "a")
	run(t, root, "commit", "-q", "--allow-empty", "-m", "b")
	run(t, root, "remote", "add", "origin", "git@github.com:acme/site.git")
	// 第一次数据源有 aaa、bbb，第二次 bbb 已经过了保留期，只剩新的 ccc
	remote := []string{"aaa 2026-11-01T00:00:00Z\nbbb 2026-11-02T00:00:00Z", "ccc 2026-12-01T00:00:00Z"}
	var paginated []bool
	gh := func(args ...string) ([]byte, error) {
		paginated = append(paginated, slices.Contains(args, "--paginate"))
		out := remote[0]
		remote = remote[1:]
		return []byte(out), nil
	}
	a := &memArchive{pushes: map[string]map[string]time.Time{}, builds: map[string]map[string]Build{}}
	c := &Collector{GH: gh, Archive: a}
	for range 2 {
		c.Refresh(context.Background(), []string{root}, time.Now().Add(-time.Hour))
	}
	p, _ := c.Get(root)
	if len(p.Pushes) != 3 {
		t.Errorf("推送应累加到 3 次: %d", len(p.Pushes))
	}
	if p.CommitsTotal != 2 {
		t.Errorf("提交总数: %d", p.CommitsTotal)
	}
	if !slices.Equal(paginated, []bool{true, false}) {
		t.Errorf("第一次拉全部，之后只拉一页: %v", paginated)
	}
}

// fakeCloudflare 按 cf 的参数返回结果：标准输出不是终端时 cf 只输出结果的 JSON
func fakeCloudflare(t *testing.T, builds []map[string]any) *Cloudflare {
	t.Helper()
	return &Cloudflare{Run: func(_ context.Context, args ...string) ([]byte, error) {
		var out any
		switch cmd := strings.Join(args, " "); {
		case strings.HasPrefix(cmd, "workers list "):
			out = []map[string]any{{"id": "tag1", "name": "site"}, {"id": "tag2", "name": "manual"}}
		case cmd == "builds workers get tag1":
			out = map[string]any{"git_repository": map[string]any{"provider_type": "github", "provider_account_name": "Acme", "repo_name": "Site"}}
		case cmd == "builds workers get tag2":
			return nil, errors.New("cf builds workers get tag2: ┌ APIError\n│ [12040] No build configuration associated with that script tag was found for this account\n│ 404 Not Found · HTTP /accounts/x/builds/workers/tag2\n└")
		case strings.HasPrefix(cmd, "builds list --worker tag1 "):
			out = builds
		default:
			t.Fatalf("没想到的 cf 命令: %s", cmd)
		}
		return json.Marshal(out)
	}}
}

func TestCloudflare(t *testing.T) {
	cf := fakeCloudflare(t, []map[string]any{
		{"build_uuid": "b1", "created_on": "2026-12-01T06:54:00.123Z", "build_outcome": "success", "build_trigger_metadata": map[string]any{"commit_hash": "abc"}},
		{"created_on": "2026-12-01T05:00:00Z", "build_outcome": "fail", "build_trigger_metadata": map[string]any{"commit_hash": "def"}},
	})
	ctx := context.Background()
	w, err := cf.Workers(ctx)
	if err != nil || len(w) != 1 || w["acme/site"] != "tag1" {
		t.Fatalf("按仓库对上 Worker: %v %v", w, err)
	}
	b, err := cf.Builds(ctx, "tag1", true)
	if err != nil || len(b) != 2 || !b[0].OK() || b[0].Commit != "abc" || b[0].ID != "b1" || b[1].OK() {
		t.Fatalf("构建 = %+v %v", b, err)
	}
	cf.Run = func(context.Context, ...string) ([]byte, error) {
		return nil, errors.New("cf workers list: Not logged in")
	}
	if _, err := cf.Workers(ctx); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Fatalf("cf 出错应原样报出: %v", err)
	}
}

func TestCloudflareRetry(t *testing.T) {
	old := cfRetryWait
	cfRetryWait = []time.Duration{0, 0}
	t.Cleanup(func() { cfRetryWait = old })
	const e500 = "cf builds workers get tag1: ┌ APIError\n│ [12001] Internal server error\n│ 500 Internal Server Error · HTTP /accounts/x/builds/workers/tag1\n└"
	ctx := context.Background()

	fails := 2
	ok := fakeCloudflare(t, nil)
	cf := &Cloudflare{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") == "builds workers get tag1" && fails > 0 {
			fails--
			return nil, errors.New(e500)
		}
		return ok.Run(ctx, args...)
	}}
	if w, err := cf.Workers(ctx); err != nil || w["acme/site"] != "tag1" {
		t.Fatalf("回两次 500 后重试成功: %v %v", w, err)
	}

	// 一直 500 时不能当成没连仓库悄悄跳过，要报错让收集器留着上一次的结果
	fails = 99
	if _, err := cf.Workers(ctx); err == nil || !strings.Contains(err.Error(), "500 Internal Server Error") {
		t.Fatalf("一直 500 应报错: %v", err)
	}
	if fails != 99-1-len(cfRetryWait) {
		t.Fatalf("重试次数不对，剩 %d", fails)
	}
}

func TestCollectorCFError(t *testing.T) {
	calls := 0
	c := &Collector{CF: &Cloudflare{Run: func(context.Context, ...string) ([]byte, error) {
		calls++
		return nil, errors.New("cf workers list: Not logged in")
	}}}
	for range 2 {
		c.Refresh(context.Background(), nil, time.Now())
	}
	if calls != 2 || !strings.Contains(c.CFError(), "Not logged in") {
		t.Fatalf("没登录时每次都重试，并记下原因: %d %q", calls, c.CFError())
	}
}

func TestCollector(t *testing.T) {
	repo := newRepo(t)
	a := commit(t, repo, "a")
	run(t, repo, "push", "-q", "origin", "main")
	// GitHub 那边有同一次推送（推送后的提交相同）和一次别处的推送
	c := &Collector{
		GH: func(args ...string) ([]byte, error) {
			return []byte(a + " 2026-12-01T03:15:11Z\nother 2026-12-01T04:00:00Z\n"), nil
		},
		CF: fakeCloudflare(t, []map[string]any{{"created_on": "2026-12-01T06:54:00Z", "build_outcome": "success"}}),
	}
	plain := t.TempDir()
	c.Refresh(context.Background(), []string{repo, plain}, time.Now().Add(-time.Hour))
	p, ok := c.Get(repo)
	if !ok || !p.CommitsOK || len(p.Commits) != 1 || !p.PushesOK || len(p.Pushes) != 2 || !p.BuildsOK || len(p.Builds) != 1 {
		t.Fatalf("项目记录 = %+v", p)
	}
	if c.Worker("acme/site") != "tag1" {
		t.Fatal("应记住仓库对应的 Worker")
	}
	if p, ok := c.Get(plain); !ok || p.CommitsOK || p.PushesOK || p.BuildsOK {
		t.Fatalf("不是 git 仓库的目录三项都取不到: %+v", p)
	}
}
