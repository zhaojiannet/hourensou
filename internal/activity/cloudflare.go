package activity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CF 运行 cf 命令并返回标准输出。测试里换成假的。
type CF func(ctx context.Context, args ...string) ([]byte, error)

// RunCF 用本机 cf 的登录状态（cf auth login）调 Cloudflare 接口，不另存令牌。
// 标准输出不是终端时 cf 只输出结果的 JSON，翻页信息和报错写到标准错误。
func RunCF(ctx context.Context, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "cf", args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, fmt.Errorf("cf %s: %s", strings.Join(args, " "), strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, fmt.Errorf("cf %s: %w", strings.Join(args, " "), err)
	}
	return out, nil
}

// Cloudflare 读 Workers Builds 的构建记录。
type Cloudflare struct {
	Run      CF
	branches map[string]string
}

type Build struct {
	ID      string
	At      time.Time
	Outcome string // success、fail、skipped、cancelled、terminated；还在构建时为空
	Commit  string
}

// Build.Outcome 里程序要区分的两种结果
const (
	BuildSuccess = "success"
	BuildFail    = "fail"
)

func (b Build) OK() bool { return b.Outcome == BuildSuccess }

// cf 出错时只给标准错误里的文字，接口的状态码从「500 Internal Server Error · HTTP /accounts/…」这样的行里认
var cfServerError = regexp.MustCompile(`\b5\d\d [A-Za-z ]+ · HTTP `)

// cfRetryWait 是接口回 5xx 后每次重试前等多久。Workers Builds 的接口会连着好几次回 500，过几秒又好了
var cfRetryWait = []time.Duration{2 * time.Second, 5 * time.Second}

func (c *Cloudflare) json(ctx context.Context, out any, args ...string) error {
	b, err := c.Run(ctx, args...)
	for _, wait := range cfRetryWait {
		if err == nil || !cfServerError.MatchString(err.Error()) {
			break
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		b, err = c.Run(ctx, args...)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("cf %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// cf workers list 每页最多 100 个
const workersPerPage = 100

// Workers 返回「owner/repo」到 Worker tag 的对应：按每个 Worker 构建设置里连着的 GitHub 仓库对上，不用手工配置。
func (c *Cloudflare) Workers(ctx context.Context) (map[string]string, error) {
	out, branches := map[string]string{}, map[string]string{}
	for page := 1; ; page++ {
		// id 就是构建接口用的 Worker tag
		var workers []struct {
			ID string `json:"id"`
		}
		if err := c.json(ctx, &workers, "workers", "list", "--page", strconv.Itoa(page), "--per-page", strconv.Itoa(workersPerPage)); err != nil {
			return nil, err
		}
		for _, w := range workers {
			var cfg struct {
				Repo struct {
					ProviderType string `json:"provider_type"`
					Owner        string `json:"provider_account_name"`
					Name         string `json:"repo_name"`
					Branch       string `json:"branch"`
				} `json:"git_repository"`
			}
			// 没连仓库的 Worker 回 404（[12040] No build configuration…），跳过；别的错交给调用方，留着上一次的结果
			if err := c.json(ctx, &cfg, "builds", "workers", "get", w.ID); err != nil {
				if strings.Contains(err.Error(), "404 Not Found") {
					continue
				}
				return nil, err
			}
			if r := cfg.Repo; r.ProviderType == "github" && r.Owner != "" && r.Name != "" {
				out[strings.ToLower(r.Owner+"/"+r.Name)] = w.ID
				branches[w.ID] = r.Branch
			}
		}
		if len(workers) < workersPerPage {
			c.branches = branches
			return out, nil
		}
	}
}

// Cloudflare 只保留 90 天的构建记录，每页 50 条；补全历史时翻到这个页数为止
const buildPages = 10

func (c *Cloudflare) Builds(ctx context.Context, tag string, all bool) ([]Build, error) {
	pages := 1
	if all {
		pages = buildPages
	}
	var out []Build
	for page := 1; page <= pages; page++ {
		var builds []struct {
			UUID      string `json:"build_uuid"`
			CreatedOn string `json:"created_on"`
			Outcome   string `json:"build_outcome"`
			Meta      struct {
				Commit string `json:"commit_hash"`
				Branch string `json:"branch"`
			} `json:"build_trigger_metadata"`
		}
		if err := c.json(ctx, &builds, "builds", "list", "--worker", tag, "--page", strconv.Itoa(page), "--per-page", "50"); err != nil {
			return nil, err
		}
		for _, b := range builds {
			at, err := time.Parse(time.RFC3339, b.CreatedOn)
			live := c.branches[tag]
			if err != nil || live != "" && b.Meta.Branch != "" && b.Meta.Branch != live {
				continue
			}
			id := b.UUID
			if id == "" {
				id = b.CreatedOn + " " + b.Meta.Commit
			}
			out = append(out, Build{ID: id, At: at, Outcome: b.Outcome, Commit: b.Meta.Commit})
		}
		if len(builds) < 50 {
			break
		}
	}
	return out, nil
}
