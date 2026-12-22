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

// Git 在仓库里运行 git，返回去掉首尾空白的输出。
// 要查的仓库可能是别人打包来的，.git/config 里能指定检查签名（gpg.program）、补取对象（core.sshCommand）、查文件改动（core.fsmonitor）时运行的程序，这几样都关掉。
func Git(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "log.showSignature=false", "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// ErrRewritten 表示提交已经不在任何分支上：被改写掉了，或者被丢弃了。
var ErrRewritten = errors.New("commit is not on any branch")

// Pushed 看提交是否已经在任何远程分支上。本机推送后远程跟踪分支立刻更新；别处推送的要 fetch 之后才看得到。
// 没有远程仓库的项目永远推送不了，返回错误让调用方当作判断不了；已经不在任何分支上的提交返回 ErrRewritten。
func Pushed(root, sha string) (bool, error) {
	if remotes, err := Git(root, "remote"); err != nil || remotes == "" {
		return false, errors.New("no git remote")
	}
	out, err := Git(root, "branch", "-r", "--contains", sha)
	if err != nil {
		return false, err
	}
	if out != "" {
		return true, nil
	}
	if out, err = Git(root, "branch", "--contains", sha); err != nil {
		return false, err
	}
	if out == "" {
		return false, ErrRewritten
	}
	return false, nil
}

func Settled(root string) bool {
	out, err := Git(root, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	for i, tree := range strings.Split(out, "\n\n") {
		lines := strings.Split(tree, "\n")
		// 不在分支上的附加工作目录是临时检出，常年留着残余改动，算进来就永远判断不出已提交
		if i > 0 && slices.Contains(lines, "detached") {
			continue
		}
		dir := strings.TrimPrefix(lines[0], "worktree ")
		if ownFilters(dir) {
			return false
		}
		if changes, err := Git(dir, "status", "--porcelain", "--ignore-submodules=dirty"); err != nil || changes != "" {
			return false
		}
		if pushed, err := Pushed(dir, "HEAD"); err != nil || !pushed {
			return false
		}
	}
	return true
}

// git status 会运行 filter 和 LFS 扩展里指定的程序，仓库自己的配置里有就不能查。
// 用 --get-regexp 筛会漏掉名字里带非法 UTF-8 字节的，所以全部列出来比前缀
func ownFilters(dir string) bool {
	out, err := Git(dir, "config", "--list", "--show-scope", "--name-only")
	if err != nil {
		return true
	}
	return slices.ContainsFunc(strings.Split(out, "\n"), func(line string) bool {
		scope, key, _ := strings.Cut(line, "\t")
		return (scope == "local" || scope == "worktree") &&
			(strings.HasPrefix(key, "filter.") || strings.HasPrefix(key, "lfs.extension."))
	})
}

// Successor 给已经不在任何分支上的提交找改写后的提交，找不到时返回空。
// amend、变基、cherry-pick 都保留作者和作者时间，先按这两样找。重新提交的（git reset 后再 commit）作者时间变了，
// 从引用日志里找包含过它的本地分支，取分支退回之后的第一个新提交。退回后还没有新提交时 undone 为真。
func Successor(root, sha string) (next string, undone bool) {
	if !hexSHA.MatchString(sha) {
		return "", false
	}
	same, near := sameAuthored(root, sha, "--branches", "--remotes")
	if same != "" {
		return same, false
	}
	if len(near) > 0 {
		return near[len(near)-1], false
	}
	out, err := Git(root, "reflog", "show", "--all", "--format=%H %gD")
	if err != nil {
		return "", false
	}
	var refs []string
	logs := map[string][]string{}
	for _, line := range strings.Split(out, "\n") {
		commit, ref, _ := strings.Cut(line, " ")
		if ref, _, _ = strings.Cut(ref, "@{"); !strings.HasPrefix(ref, "refs/heads/") {
			continue
		}
		if logs[ref] == nil {
			refs = append(refs, ref)
		}
		logs[ref] = append(logs[ref], commit)
	}
	// 在分支上做的提交，引用日志里就有它自己；逐条查包含关系很慢，没有时才查
	for _, had := range []func(string) bool{
		func(c string) bool { return strings.HasPrefix(c, sha) },
		func(c string) bool { return Contains(root, sha, c) },
	} {
		for _, ref := range refs {
			log := logs[ref]
			i := slices.IndexFunc(log, had)
			if i < 0 {
				continue
			}
			// 引用日志从新到旧排
			for _, c := range slices.Backward(log[:i]) {
				if !Contains(root, c, sha) {
					short, err := Git(root, "rev-parse", "--short", c)
					if err != nil {
						return "", false
					}
					return short, false
				}
			}
			undone = true
		}
		if undone {
			break
		}
	}
	return "", undone
}

// PushedCopy 给还在本地分支上、没推送的提交找远程分支上改写后的那个，找不到时返回空。
// 改写历史前留了备份分支、或别的 worktree 还停在旧提交上时，旧提交一直在分支上，Pushed 不会返回 ErrRewritten。
// 同一秒里可能做了几个提交，标题或改动内容也要相同才算。
func PushedCopy(root, sha string) string {
	if !hexSHA.MatchString(sha) || awaitsPush(root, sha) {
		return ""
	}
	same, near := sameAuthored(root, sha, "--remotes")
	if same != "" {
		return same
	}
	if i := slices.IndexFunc(near, func(c string) bool { return samePatch(root, sha, c) }); i >= 0 {
		return near[i]
	}
	return ""
}

// awaitsPush 看包含 sha 的本地分支里有没有推送过的（远程有同名分支）：有就还会再推，sha 要等那次推送，
// 远程上跟它相同的可能是 cherry-pick 到别处的，也可能是改写前的。
// 不看上游设置：从 origin/main 建的功能分支，上游默认就是 origin/main，但它不会推到那里。
func awaitsPush(root, sha string) bool {
	heads, err := Git(root, "for-each-ref", "--contains", sha, "--format=%(refname:lstrip=2)", "refs/heads")
	if err != nil {
		return false
	}
	remotes, err := Git(root, "for-each-ref", "--format=%(refname:lstrip=3)", "refs/remotes")
	if err != nil {
		return false
	}
	pushed := strings.Split(remotes, "\n")
	return slices.ContainsFunc(strings.Split(heads, "\n"), func(b string) bool { return b != "" && slices.Contains(pushed, b) })
}

// samePatch 看两个提交的改动内容是否相同，空提交不算。
func samePatch(root, a, b string) bool {
	if files, err := Git(root, "diff-tree", "-r", "--root", "--no-commit-id", "--name-only", a); err != nil || files == "" {
		return false
	}
	out, err := Git(root, "rev-list", "--cherry-mark", a+"..."+b, "--not", a+"^@", b+"^@")
	return err == nil && strings.HasPrefix(out, "=")
}

// sameAuthored 在 refs 指定的分支上找作者、作者时间跟 sha 相同的提交：same 的标题也相同；没有 same 时，near 是其余的，从新到旧排。
func sameAuthored(root, sha string, refs ...string) (same string, near []string) {
	out, err := Git(root, "show", "-s", "--format=%ct%x09%at %ae%x09%s", sha)
	old := strings.SplitN(out, "\t", 3)
	if err != nil || len(old) != 3 {
		return "", nil
	}
	if out, err = Git(root, append([]string{"log", "--since=@" + old[0], "--format=%h%x09%at %ae%x09%s"}, refs...)...); err != nil {
		return "", nil
	}
	for _, line := range strings.Split(out, "\n") {
		// sha 之前的提交不是它改写来的
		f := strings.SplitN(line, "\t", 3)
		if len(f) != 3 || f[1] != old[1] || Contains(root, f[0], sha) {
			continue
		}
		if f[2] == old[2] {
			return f[0], nil
		}
		near = append(near, f[0])
	}
	return "", near
}

// InAny 看 sha 是否包含在 heads 里的任何一个提交中，本机没有的 head 不算。
func InAny(root, sha string, heads []string) bool {
	if len(heads) == 0 || !hexSHA.MatchString(sha) {
		return false
	}
	out, err := Git(root, append([]string{"rev-list", "-n1", "--ignore-missing", sha, "--not"}, heads...)...)
	return err == nil && out == ""
}

// Contains 看 sha 是否已经包含在 commit 里（commit 就是它，或在它之后）。
func Contains(root, sha, commit string) bool {
	_, err := Git(root, "merge-base", "--is-ancestor", sha, commit)
	return err == nil
}

// CommitTimes 返回 since 之后所有分支上（包括拉下来的远程分支）所有人的提交时间，以及最近一次提交的时间。
func CommitTimes(root string, since time.Time) ([]time.Time, time.Time, error) {
	out, err := Git(root, "log", "--exclude=refs/stash", "--all", "--since=@"+strconv.FormatInt(since.Unix(), 10), "--format=%ct")
	if err != nil {
		return nil, time.Time{}, err
	}
	times := parseUnixLines(out)
	last, err := Git(root, "log", "--exclude=refs/stash", "--all", "-1", "--format=%ct")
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
	out, err := Git(root, "rev-list", "--exclude=refs/stash", "--all", "--count")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(out))
}

// ErrNoContent 表示提交在仓库里，但本机没有它改动的文件内容（git clone --filter 的仓库）。
var ErrNoContent = errors.New("commit content is not available locally")

// CommitLines 是提交改动的行数，用来估工作量。不在这个仓库里的提交返回错误。
func CommitLines(root, sha string) (int, error) {
	// 提交号来自 task add、task update 的 --commit，没校验过；以「-」开头会被 git 当成参数（如 --output 写文件）
	if !hexSHA.MatchString(sha) {
		return 0, errors.New("invalid commit sha")
	}
	out, err := Git(root, "-c", "core.quotepath=off", "show", "--numstat", "--format=", sha)
	if err != nil {
		if _, e := Git(root, "cat-file", "-e", sha+"^{commit}"); e == nil {
			return 0, ErrNoContent
		}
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
	out, err := Git(root, "reflog", "show", "--all", "--date=unix", "--format=%H %gd %gs")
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
	url, err := Git(root, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	m := githubRemote.FindStringSubmatch(url)
	if m == nil {
		return "", errors.New("origin is not a GitHub repository")
	}
	return strings.ToLower(m[1] + "/" + m[2]), nil
}
