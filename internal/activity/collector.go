package activity

import (
	"context"
	"errors"
	"log"
	"maps"
	"os/exec"
	"slices"
	"sync"
	"time"
)

// Project 是一个项目的原始记录，按今天、本周、总计计数交给页面做。
type Project struct {
	Commits      []time.Time // since 之后的提交
	CommitsTotal int
	LastCommit   time.Time
	CommitsOK    bool
	// 本机推送记录和 GitHub 仓库活动按提交哈希去重后的推送时间；接了 Archive 时是存下来的全部
	Pushes   []time.Time
	PushesOK bool
	Builds   []Build
	BuildsOK bool // cf 没装、没登录，或者这个项目没连 Workers Builds 时为 false
	Repo     string
}

// Archive 把拉到的推送、构建存起来。GitHub、Cloudflare、本机 git 只保留 30 到 90 天，存下来总数才能一直累加。
type Archive interface {
	SavePushes(root string, pushes map[string]time.Time) error
	Pushes(root string) ([]time.Time, error)
	SaveBuilds(root string, builds []Build) error
	Builds(root string) ([]Build, error)
}

// Collector 定时拉各项目的记录放在内存里；页面只读内存，不等网络。
type Collector struct {
	GH GH
	CF *Cloudflare // 为 nil 时不读构建记录
	// Archive 为 nil 时只用这一次拉到的记录
	Archive Archive
	// 服务起来后每个仓库、每个 Worker 先拉一次全部历史，之后只拉最新一页
	full map[string]bool

	mu        sync.RWMutex
	projects  map[string]Project
	workers   map[string]string
	workersAt time.Time
	cfErr     string
}

// 构建触发器连的仓库很少改，对应关系隔一小时才重新查
const workersTTL = time.Hour

func (c *Collector) Get(root string) (Project, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	p, ok := c.projects[root]
	return p, ok
}

// Workers 返回「owner/repo」到 Worker tag 对应关系的副本。
func (c *Collector) Workers() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return maps.Clone(c.workers)
}

// Repos 是读过 GitHub 推送记录的仓库（owner/repo），按名字排好
func (c *Collector) Repos() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []string
	for _, p := range c.projects {
		if p.Repo != "" && !slices.Contains(out, p.Repo) {
			out = append(out, p.Repo)
		}
	}
	slices.Sort(out)
	return out
}

func (c *Collector) SeedWorkers(m map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workers = m
}

// Worker 返回项目对应的 Worker tag，项目没连 Workers Builds 时返回空。
func (c *Collector) Worker(repo string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.workers[repo]
}

// Refresh 重新拉 roots 里每个项目的记录。since 是要计数的最早时间（本周一 0 点）。
func (c *Collector) Refresh(ctx context.Context, roots []string, since time.Time) {
	workers := c.refreshWorkers(ctx)
	next := map[string]Project{}
	for _, root := range roots {
		var p Project
		var err error
		if p.Commits, p.LastCommit, err = CommitTimes(root, since); err == nil {
			p.CommitsOK = true
			p.CommitsTotal, _ = CommitCount(root)
		}
		pushes, err := LocalPushes(root)
		if err == nil {
			p.PushesOK = true
		} else {
			pushes = map[string]time.Time{}
		}
		repo, err := GitHubRepo(root)
		if err == nil {
			p.Repo = repo
			if c.GH != nil {
				key := "github " + repo
				if remote, err := GitHubPushes(c.GH, repo, c.Archive == nil || !c.full[key]); err == nil {
					p.PushesOK = true
					c.markFull(key)
					for sha, at := range remote {
						if old, ok := pushes[sha]; !ok || at.Before(old) {
							pushes[sha] = at
						}
					}
				} else {
					log.Print(err)
				}
			}
			if tag := workers[repo]; tag != "" && c.CF != nil {
				key := "cloudflare " + tag
				if p.Builds, err = c.CF.Builds(ctx, tag, c.Archive == nil || !c.full[key]); err == nil {
					p.BuildsOK = true
					c.markFull(key)
				} else {
					log.Print(err)
				}
			}
		}
		p.Pushes = slices.Collect(maps.Values(pushes))
		if c.Archive != nil {
			c.archive(root, &p, pushes)
		}
		next[root] = p
	}
	c.mu.Lock()
	c.projects = next
	c.mu.Unlock()
}

func (c *Collector) markFull(key string) {
	if c.full == nil {
		c.full = map[string]bool{}
	}
	c.full[key] = true
}

// archive 存下这次拉到的记录，再换成存下来的全部。存取出错时退回只用这次拉到的。
func (c *Collector) archive(root string, p *Project, pushes map[string]time.Time) {
	if p.PushesOK {
		if err := c.Archive.SavePushes(root, pushes); err != nil {
			log.Print(err)
		} else if all, err := c.Archive.Pushes(root); err != nil {
			log.Print(err)
		} else {
			p.Pushes = all
		}
	}
	if p.BuildsOK {
		if err := c.Archive.SaveBuilds(root, p.Builds); err != nil {
			log.Print(err)
		} else if all, err := c.Archive.Builds(root); err != nil {
			log.Print(err)
		} else {
			p.Builds = all
		}
	}
}

func (c *Collector) refreshWorkers(ctx context.Context) map[string]string {
	c.mu.RLock()
	workers, at := c.workers, c.workersAt
	c.mu.RUnlock()
	if c.CF == nil || (workers != nil && time.Since(at) < workersTTL) {
		return workers
	}
	w, err := c.CF.Workers(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		// cf 没装、没登录时每 5 分钟都会失败，同样的错误只记一次
		if err.Error() != c.cfErr {
			log.Print(err)
		}
		c.cfErr = err.Error()
		if errors.Is(err, exec.ErrNotFound) {
			c.workers = map[string]string{}
		}
		return c.workers
	}
	c.workers, c.workersAt, c.cfErr = w, time.Now(), ""
	return w
}

// CFError 返回最近一次查 Worker 失败的原因，成功过就是空。
func (c *Collector) CFError() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.cfErr
}
