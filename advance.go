package main

import (
	"encoding/json"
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

// unpushedOf 返回还没推送的提交。判断不了（没有远程仓库、提交已被改写掉）时返回错误，调用方都按已上线处理，不让任务一直卡在等待
func unpushedOf(root string, commits []string) ([]string, error) {
	var out []string
	for _, c := range commits {
		ok, err := activity.Pushed(root, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// holdUpdate 是改现有任务时的 holdDone：任务已经记下的提交加上这次的一起看
func (e *env) holdUpdate(t store.Task, p *store.Patch) (string, error) {
	if p.Status == nil || *p.Status != store.Done {
		return "", nil
	}
	old, err := e.st.Commits(t.ID)
	if err != nil {
		return "", err
	}
	return e.holdDone(t.Project, append(old, p.Commits...), p), nil
}

// holdDone 在要标成完成时检查提交上线没有：没推送、或连着 Cloudflare 构建的项目，留在进行中并交给页面服务自动完成。
// 返回要告诉 Claude 的话；判断不了（没有提交、不是 git 仓库）时照原样标完成。
func (e *env) holdDone(root string, commits []string, p *store.Patch) string {
	if p.Status == nil || *p.Status != store.Done || len(commits) == 0 {
		return ""
	}
	unpushed, err := unpushedOf(root, commits)
	if err != nil {
		return ""
	}
	stage := store.Push
	if len(unpushed) == 0 {
		repo, err := activity.GitHubRepo(root)
		if err != nil || loadWorkers(e.dataDir)[repo] == "" {
			return ""
		}
		stage = store.Deploy
	}
	doing, auto, zero, empty := store.Doing, true, int64(0), ""
	p.Status, p.Stage, p.WaitNote, p.WaitTask, p.AutoDone = &doing, &stage, &empty, &zero, &auto
	if len(unpushed) > 0 {
		return fmt.Sprintf("commit %s is not pushed yet, so the task stays in progress; hourensou marks it done automatically once it is pushed and deployed", unpushed[0])
	}
	return "the commits are pushed but Cloudflare has not built them yet, so the task stays in progress; hourensou marks it done automatically when the build succeeds"
}

// advance 把在等推送、部署的任务往前推：推送了、构建成功了就自动改成完成。页面服务每分钟跑一次。
func advance(st *store.Store, col *activity.Collector) {
	reopenUnpushed(st)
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
		commits, err := st.Commits(t.ID)
		if err != nil || len(commits) == 0 {
			continue
		}
		if un, err := unpushedOf(t.Project, commits); err != nil || len(un) == 0 {
			continue
		}
		doing, stage, auto := store.Doing, store.Push, true
		if err := st.UpdateTask(t.ID, "", store.Patch{Status: &doing, Stage: &stage, AutoDone: &auto,
			Log: "有提交还没推送"}); err != nil {
			log.Printf("task #%d: %v", t.ID, err)
		}
	}
}

func advanceTask(st *store.Store, col *activity.Collector, t store.Task) error {
	commits, err := st.Commits(t.ID)
	if err != nil || len(commits) == 0 {
		return err
	}
	un, err := unpushedOf(t.Project, commits)
	if err != nil {
		return finish(st, t, 0, "判断不了提交有没有推送："+err.Error())
	}
	if len(un) > 0 {
		return setStage(st, t, store.Push)
	}
	repo, _ := activity.GitHubRepo(t.Project)
	if repo == "" || col.Worker(repo) == "" {
		// 页面服务没开着的时候推送的，完成时间按推送时间算，不按发现的时间
		var at int64
		if pt := activity.PushedAt(t.Project, commits); !pt.IsZero() {
			at = pt.Unix()
		}
		return finish(st, t, at, "已推送")
	}
	p, ok := col.Get(t.Project)
	if !ok || !p.BuildsOK {
		return setStage(st, t, store.Deploy)
	}
	builds := slices.Clone(p.Builds)
	slices.SortFunc(builds, func(a, b activity.Build) int { return a.At.Compare(b.At) })
	// 从早到晚找第一个包含全部提交的构建：成功就完成；失败的要等后面有成功的
	failed := false
	for _, b := range builds {
		if b.Commit == "" || !containsAll(t.Project, commits, b.Commit) {
			continue
		}
		switch b.Outcome {
		case activity.BuildSuccess:
			return finish(st, t, b.At.Unix(), "Cloudflare 构建成功")
		case activity.BuildFail:
			failed = true
		}
	}
	if failed {
		return setStage(st, t, store.Failed)
	}
	return setStage(st, t, store.Deploy)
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
