// Package activity 收集项目的提交、推送和 Cloudflare 构建记录，也用来判断任务的提交有没有推送、部署。
package activity

import (
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func git(root string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	return strings.TrimSpace(string(out)), err
}

// ErrRewritten 表示提交已经不在任何分支上：被改写掉了，或者被丢弃了。
var ErrRewritten = errors.New("commit is not on any branch")

// Pushed 看提交是否已经在任何远程分支上。本机推送后远程跟踪分支立刻更新；别处推送的要 fetch 之后才看得到。
// 没有远程仓库的项目永远推送不了，返回错误让调用方当作判断不了；已经不在任何分支上的提交返回 ErrRewritten。
func Pushed(root, sha string) (bool, error) {
	if remotes, err := git(root, "remote"); err != nil || remotes == "" {
		return false, errors.New("no git remote")
	}
	out, err := git(root, "branch", "-r", "--contains", sha)
	if err != nil {
		return false, err
	}
	if out != "" {
		return true, nil
	}
	if out, err = git(root, "branch", "--contains", sha); err != nil {
		return false, err
	}
	if out == "" {
		return false, ErrRewritten
	}
	return false, nil
}

// Successor 给已经不在任何分支上的提交找改写后的提交：引用日志里包含过它的本地分支，现在的最新提交。
// git 不记新旧提交的对应关系，worktree 的分支也在同一份引用日志里。找不到这样的分支时返回空。
// 分支只是退回到它之前、还没有重新提交时，undone 为真。
func Successor(root, sha string) (next string, undone bool) {
	out, err := git(root, "reflog", "show", "--all", "--format=%H %gD")
	if err != nil {
		return "", false
	}
	for _, line := range strings.Split(out, "\n") {
		old, ref, _ := strings.Cut(line, " ")
		if !strings.HasPrefix(ref, "refs/heads/") || !Contains(root, sha, old) {
			continue
		}
		ref, _, _ = strings.Cut(ref, "@{")
		tip, err := git(root, "rev-parse", "--short", ref)
		if err != nil {
			return "", false
		}
		return tip, Contains(root, tip, sha)
	}
	return "", false
}

// Contains 看 sha 是否已经包含在 commit 里（commit 就是它，或在它之后）。
func Contains(root, sha, commit string) bool {
	_, err := git(root, "merge-base", "--is-ancestor", sha, commit)
	return err == nil
}

// CommitTimes 返回 since 之后所有分支上（包括拉下来的远程分支）所有人的提交时间，以及最近一次提交的时间。
func CommitTimes(root string, since time.Time) ([]time.Time, time.Time, error) {
	out, err := git(root, "log", "--all", "--since=@"+strconv.FormatInt(since.Unix(), 10), "--format=%ct")
	if err != nil {
		return nil, time.Time{}, err
	}
	times := parseUnixLines(out)
	last, err := git(root, "log", "--all", "-1", "--format=%ct")
	if err != nil {
		return nil, time.Time{}, err
	}
	var lastAt time.Time
	if l := parseUnixLines(last); len(l) > 0 {
		lastAt = l[0]
	}
	return times, lastAt, nil
}

// CommitCount 是所有分支上所有人的提交总数。
func CommitCount(root string) (int, error) {
	out, err := git(root, "rev-list", "--all", "--count")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// CommitLines 是提交改动的行数，用来估工作量。不在这个仓库里的提交返回错误。
func CommitLines(root, sha string) (int, error) {
	// 提交号来自 task add、task update 的 --commit，没校验过；以「-」开头会被 git 当成参数（如 --output 写文件）
	if !hexSHA.MatchString(sha) {
		return 0, errors.New("invalid commit sha")
	}
	out, err := git(root, "-c", "core.quotepath=off", "show", "--numstat", "--format=", sha)
	if err != nil {
		return 0, err
	}
	return numstatLines(out), nil
}

var hexSHA = regexp.MustCompile(`^[0-9a-fA-F]{4,64}$`)

// 锁文件、压缩产物、依赖目录是工具生成的，改动再多也不算工作量
var generated = regexp.MustCompile(`(^|/)(go\.sum|package-lock\.json|pnpm-lock\.yaml|yarn\.lock|bun\.lockb?|composer\.lock|Cargo\.lock|Gemfile\.lock|poetry\.lock|uv\.lock)$|\.min\.(js|css)$|\.map$|(^|/)(vendor|node_modules|dist)/`)

// fileLineCap 是单个文件计入的上限：手写代码一次很少改到上千行，超过的多半是生成的 CSS、快照、数据文件
const fileLineCap = 1000

// numstatLines 把 git show --numstat 的输出折成改动行数：删除只算一半，删代码比写代码省力；二进制文件不算。
func numstatLines(out string) int {
	total := 0
	for _, line := range strings.Split(out, "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 || generated.MatchString(f[2]) {
			continue
		}
		added, err1 := strconv.Atoi(f[0])
		deleted, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		total += min(added+deleted/2, fileLineCap)
	}
	return total
}

func parseUnixLines(s string) []time.Time {
	var out []time.Time
	for _, line := range strings.Fields(s) {
		if n, err := strconv.ParseInt(line, 10, 64); err == nil {
			out = append(out, time.Unix(n, 0))
		}
	}
	return out
}

// LocalPushes 从本机 git 的引用日志里取推送记录：推送后的提交哈希到推送时间。
// 一次推送会在 origin/main、origin/HEAD 等几个远程跟踪引用上各留一条，按哈希合成一条。git 默认保留 90 天。
func LocalPushes(root string) (map[string]time.Time, error) {
	out, err := git(root, "reflog", "show", "--all", "--date=unix", "--format=%H %gd %gs")
	if err != nil {
		return nil, err
	}
	pushes := map[string]time.Time{}
	for _, line := range strings.Split(out, "\n") {
		sha, rest, ok := strings.Cut(line, " ")
		if !ok || !strings.HasSuffix(rest, " update by push") {
			continue
		}
		i, j := strings.LastIndex(rest, "@{"), strings.Index(rest, "} ")
		if i < 0 || j < i {
			continue
		}
		n, err := strconv.ParseInt(rest[i+2:j], 10, 64)
		if err != nil {
			continue
		}
		at := time.Unix(n, 0)
		if old, ok := pushes[sha]; !ok || at.Before(old) {
			pushes[sha] = at
		}
	}
	return pushes, nil
}

// PushedAt 返回本机第一次推送后、远程分支包含全部 shas 的那次推送的时间。
// 别处推送再 fetch 下来的没有推送记录，返回零值。
func PushedAt(root string, shas []string) time.Time {
	pushes, err := LocalPushes(root)
	if err != nil || len(shas) == 0 {
		return time.Time{}
	}
	heads := make([]string, 0, len(pushes))
	for h := range pushes {
		heads = append(heads, h)
	}
	slices.SortFunc(heads, func(a, b string) int { return pushes[a].Compare(pushes[b]) })
	for _, h := range heads {
		if !slices.ContainsFunc(shas, func(s string) bool { return !Contains(root, s, h) }) {
			return pushes[h]
		}
	}
	return time.Time{}
}

var githubRemote = regexp.MustCompile(`github\.com[:/]([^/]+)/([^/]+?)(?:\.git)?/?$`)

// GitHubRepo 从 origin 的地址取出「owner/repo」，不是 GitHub 仓库时返回错误。
func GitHubRepo(root string) (string, error) {
	url, err := git(root, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	m := githubRemote.FindStringSubmatch(url)
	if m == nil {
		return "", errors.New("origin is not a GitHub repository")
	}
	return strings.ToLower(m[1] + "/" + m[2]), nil
}
