package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// workersFile 由页面服务写：哪些 GitHub 仓库连着 Cloudflare 构建。命令行（Bash 工具里）拿不到 Cloudflare 令牌，靠它判断
const workersFile = "cloudflare-workers.json"

func saveWorkers(dataDir string, m map[string]string) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dataDir, workersFile), b, 0o600)
}

func loadWorkers(dataDir string) map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(dataDir, workersFile)); err == nil {
		json.Unmarshal(b, &m)
	}
	return m
}

// 只要有一个确定没推送就不报错：改写前后的提交可能挂在同一个任务上，要等新的那个推送
func unpushedOf(st *store.Store, commits []store.CommitRef) ([]string, error) {
	var out []string
	var unknown error
	for _, c := range commits {
		ok, err := activity.Pushed(c.Root, c.SHA)
		switch {
		case err != nil:
			unknown = err
		case !ok && !everPushed(st, c):
			out = append(out, c.SHA)
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	return nil, unknown
}

// followRewritten 把已被改写掉的提交换成改写后的；旧提交还在本地分支上时，只换成已经推送了的。undone 是撤回了还没重新提交的。找不到改写后的提交时留着原来的。
func followRewritten(commits []store.CommitRef) (out []store.CommitRef, undone []string) {
	out = followPushed(commits)
	for i, c := range out {
		if _, err := activity.Pushed(c.Root, c.SHA); !errors.Is(err, activity.ErrRewritten) {
			continue
		}
		switch next, back := activity.Successor(c.Root, c.SHA); {
		case back:
			undone = append(undone, c.SHA)
		case next != "":
			out[i].SHA = next
		}
	}
	return out, undone
}

func followPushed(commits []store.CommitRef) []store.CommitRef {
	out := slices.Clone(commits)
	for i, c := range out {
		if ok, err := activity.Pushed(c.Root, c.SHA); err == nil && !ok {
			out[i].SHA = cmp.Or(activity.PushedCopy(c.Root, c.SHA), c.SHA)
		}
	}
	return out
}

// saveRewritten 把换好的提交存进任务：旧提交会被 git 清理掉，远程分支也会删掉，那时就找不到对应的新提交了。
func saveRewritten(st *store.Store, id int64, old, next []store.CommitRef) error {
	for i, c := range next {
		if c.SHA != old[i].SHA {
			if err := st.ReplaceCommit(id, old[i].SHA, c.SHA); err != nil {
				return err
			}
		}
	}
	return nil
}

// everPushed 看提交是否推送过，按存下来的推送记录算：远程分支合并后删掉了，Pushed 就查不到了。
func everPushed(st *store.Store, c store.CommitRef) bool {
	heads, err := st.PushedHeads(c.Root)
	if err != nil {
		log.Print(err)
		return false
	}
	return activity.InAny(c.Root, c.SHA, heads)
}

// byRoot 把提交按所在仓库分组，仓库按第一次出现的顺序排。
func byRoot(commits []store.CommitRef) (roots []string, shas map[string][]string) {
	shas = map[string][]string{}
	for _, c := range commits {
		if _, ok := shas[c.Root]; !ok {
			roots = append(roots, c.Root)
		}
		shas[c.Root] = append(shas[c.Root], c.SHA)
	}
	return roots, shas
}

// holdUpdate 是改现有任务时的 holdDone：任务已经记下的提交加上这次的一起看
func (e *env) holdUpdate(t store.Task, p *store.Patch) (string, error) {
	if p.Status == nil || *p.Status != store.Done || t.Status == store.Done {
		return "", nil
	}
	old, err := e.st.CommitRefs(t.ID)
	if err != nil {
		return "", err
	}
	return e.holdDone(append(old, p.CommitList(t.Project)...), p), nil
}

// holdDone 在要标成完成时检查提交上线没有：没推送、或连着 Cloudflare 构建的项目，留在进行中并交给页面服务自动完成。
// 返回要告诉 Claude 的话；判断不了（没有提交、不是 git 仓库）时照原样标完成。
func (e *env) holdDone(commits []store.CommitRef, p *store.Patch) string {
	if p.Status == nil || *p.Status != store.Done || len(commits) == 0 {
		return ""
	}
	commits, unpushed := followRewritten(commits)
	if len(unpushed) == 0 {
		var err error
		if unpushed, err = unpushedOf(e.st, commits); err != nil {
			return ""
		}
	}
	stage := store.Push
	if len(unpushed) == 0 {
		workers := loadWorkers(e.dataDir)
		roots, _ := byRoot(commits)
		if !slices.ContainsFunc(roots, func(r string) bool {
			repo, err := activity.GitHubRepo(r)
			return err == nil && workers[repo] != ""
		}) {
			return ""
		}
		stage = store.Deploy
	}
	doing, auto, zero, empty := store.Doing, true, int64(0), ""
	p.Status, p.Stage, p.WaitNote, p.WaitTask, p.Todo, p.AutoDone = &doing, &stage, &empty, &zero, &empty, &auto
	if len(unpushed) > 0 {
		return fmt.Sprintf("commit %s is not pushed yet, so the task stays in progress; hourensou marks it done automatically once it is pushed and deployed", unpushed[0])
	}
	return "the commits are pushed but Cloudflare has not built them yet, so the task stays in progress; hourensou marks it done automatically when the build succeeds"
}

// advance 把在等推送、部署的任务往前推：推送了、构建成功了就自动改成完成。页面服务每分钟跑一次。
func advance(st *store.Store, col *activity.Collector) {
	reopenUnpushed(st)
	reopenFailed(st, col)
	leaveCommitStage(st)
	resumeScheduled(st)
	tasks, err := st.AutoTasks()
	if err != nil {
		log.Print(err)
		return
	}
	for _, t := range tasks {
		if err := advanceTask(st, col, t); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
		}
	}
}

func resumeScheduled(st *store.Store) {
	tasks, err := st.Tasks("")
	if err != nil {
		log.Print(err)
		return
	}
	today, doing := st.Now().Format("2006-01-02"), store.Doing
	for _, t := range tasks {
		if t.Status != store.Scheduled || !t.Leftover() || t.PlanStart > today {
			continue
		}
		if err := st.UpdateTask(t.ID, "", store.Patch{Status: &doing}); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
		}
	}
}

func leaveCommitStage(st *store.Store) {
	tasks, err := st.Tasks("")
	if err != nil {
		log.Print(err)
		return
	}
	for _, t := range tasks {
		if t.Status != store.Doing || t.Stage != store.Commit || t.AutoDone {
			continue
		}
		commits, err := st.CommitRefs(t.ID)
		if err != nil || len(commits) == 0 {
			continue
		}
		next, undone := followRewritten(commits)
		if len(undone) > 0 {
			continue
		}
		if un, err := unpushedOf(st, next); err != nil || len(un) > 0 {
			continue
		}
		if err := saveRewritten(st, t.ID, commits, next); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
			continue
		}
		roots, _ := byRoot(next)
		if !slices.Contains(roots, t.Project) {
			roots = append(roots, t.Project)
		}
		if slices.ContainsFunc(roots, func(r string) bool { return !activity.Settled(r) }) {
			continue
		}
		if err := setStage(st, t, store.Verify); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
		}
	}
}

// reopenUnpushed 把已经标了完成、挂的提交却还没推送的任务改回进行中·待推送，交给 advance 自动完成。
// 别的会话直接把状态改成完成、或 holdDone 判断不了时（当时不是 git 仓库）都会这样。
func reopenUnpushed(st *store.Store) {
	tasks, err := st.Tasks("")
	if err != nil {
		log.Print(err)
		return
	}
	since := store.DoneSince(st.Now())
	for _, t := range tasks {
		if t.Status != store.Done || t.DoneAt < since {
			continue
		}
		commits, err := st.CommitRefs(t.ID)
		if err != nil || len(commits) == 0 {
			continue
		}
		if un, err := unpushedOf(st, commits); err != nil || len(un) == 0 {
			continue
		}
		next := followPushed(commits)
		if err := saveRewritten(st, t.ID, commits, next); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
			continue
		}
		if un, err := unpushedOf(st, next); err != nil || len(un) == 0 {
			continue
		}
		doing, stage, auto := store.Doing, store.Push, true
		if err := st.UpdateTask(t.ID, "", store.Patch{Status: &doing, Stage: &stage, AutoDone: &auto,
			Log: "有提交还没推送"}); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
		}
	}
}

func reopenFailed(st *store.Store, col *activity.Collector) {
	tasks, err := st.Tasks("")
	if err != nil {
		log.Print(err)
		return
	}
	since := store.DoneSince(st.Now())
	for _, t := range tasks {
		if t.Status != store.Done || t.DoneAt < since || t.UpdatedBy == store.ByManual {
			continue
		}
		commits, err := st.CommitRefs(t.ID)
		if err != nil || len(commits) == 0 {
			continue
		}
		roots, shas := byRoot(commits)
		if !slices.ContainsFunc(roots, func(r string) bool { return buildBroken(col, r, shas[r]) }) {
			continue
		}
		doing, stage, auto := store.Doing, store.Failed, true
		if err := st.UpdateTask(t.ID, "", store.Patch{Status: &doing, Stage: &stage, AutoDone: &auto, Log: "接着改的提交构建失败"}); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
		}
	}
}

func buildBroken(col *activity.Collector, root string, shas []string) bool {
	p, ok := col.Get(root)
	if !ok || !p.BuildsOK {
		return false
	}
	var last, good activity.Build
	for _, b := range p.Builds {
		if b.Commit == "" || b.Outcome != activity.BuildSuccess && b.Outcome != activity.BuildFail {
			continue
		}
		if b.At.After(last.At) {
			last = b
		}
		if b.OK() && b.At.After(good.At) {
			good = b
		}
	}
	return last.Outcome == activity.BuildFail && containsAll(root, shas, last.Commit) &&
		(good.Commit == "" || !containsAll(root, shas, good.Commit))
}

func advanceTask(st *store.Store, col *activity.Collector, t store.Task) error {
	commits, err := st.CommitRefs(t.ID)
	if err != nil || len(commits) == 0 {
		return err
	}
	old := commits
	commits, undone := followRewritten(old)
	if err := saveRewritten(st, t.ID, old, commits); err != nil {
		return err
	}
	if len(undone) > 0 {
		return setStage(st, t, store.Push)
	}
	un, err := unpushedOf(st, commits)
	if err != nil {
		return finish(st, t, 0, "判断不了提交有没有推送："+err.Error())
	}
	if len(un) > 0 {
		return setStage(st, t, store.Push)
	}
	// 提交可能分在几个仓库，每个仓库各自上线，都上线了才完成，完成时间取最晚上线的那个
	roots, shas := byRoot(commits)
	var last int64
	built, waiting := false, store.Stage("")
	for _, root := range roots {
		at, stage, b := liveAt(col, root, shas[root])
		switch {
		case stage == store.Failed:
			waiting = store.Failed
		case stage != "" && waiting == "":
			waiting = stage
		}
		last, built = max(last, at), built || b
	}
	if waiting != "" {
		return setStage(st, t, waiting)
	}
	if built {
		return finish(st, t, last, "Cloudflare 构建成功")
	}
	return finish(st, t, last, "已推送")
}

// liveAt 看一个仓库里已经推送的这些提交上线没有。上线了返回上线时间（不知道时为 0）、是否经过 Cloudflare 构建；
// 还没上线返回要停在的阶段。
func liveAt(col *activity.Collector, root string, shas []string) (int64, store.Stage, bool) {
	repo, _ := activity.GitHubRepo(root)
	if repo == "" || col.Worker(repo) == "" {
		// 页面服务没开着的时候推送的，完成时间按推送时间算，不按发现的时间
		if pt := activity.PushedAt(root, shas); !pt.IsZero() {
			return pt.Unix(), "", false
		}
		return 0, "", false
	}
	p, ok := col.Get(root)
	if !ok || !p.BuildsOK {
		return 0, store.Deploy, false
	}
	builds := slices.Clone(p.Builds)
	slices.SortFunc(builds, func(a, b activity.Build) int { return a.At.Compare(b.At) })
	// 从早到晚找第一个包含全部提交的构建：成功就算上线；失败的要等后面有成功的
	failed := false
	for _, b := range builds {
		if b.Commit == "" || !containsAll(root, shas, b.Commit) {
			continue
		}
		switch b.Outcome {
		case activity.BuildSuccess:
			return b.At.Unix(), "", true
		case activity.BuildFail:
			failed = true
		}
	}
	if failed {
		return 0, store.Failed, false
	}
	return 0, store.Deploy, false
}

func containsAll(root string, commits []string, build string) bool {
	for _, c := range commits {
		if !activity.Contains(root, c, build) {
			return false
		}
	}
	return true
}

func setStage(st *store.Store, t store.Task, stage store.Stage) error {
	if t.Stage == stage {
		return nil
	}
	return st.UpdateTask(t.ID, "", store.Patch{Stage: &stage})
}

func finish(st *store.Store, t store.Task, at int64, logText string) error {
	done := store.Done
	return st.UpdateTask(t.ID, "", store.Patch{Status: &done, At: at, Log: logText})
}
