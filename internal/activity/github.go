package activity

import (
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// GH 运行 gh 命令并返回标准输出。测试里换成假的。
type GH func(args ...string) ([]byte, error)

// RunGH 用本机 gh 的登录状态调 GitHub 接口，不另存令牌。
func RunGH(args ...string) ([]byte, error) {
	return exec.Command("gh", args...).Output()
}

// GitHubPushes 返回仓库的推送（所有人、所有分支，含强制推送；新分支第一次推送只记成 branch_creation）：推送后的提交哈希到推送时间。
// 用的是仓库活动接口，文档没写保留期限；事件接口只给 30 天、最多 300 条。all 为假时只取最新的 100 条。
// 接口不保证实时，所以要跟 LocalPushes 合起来用。
func GitHubPushes(gh GH, repo string, all bool) (map[string]time.Time, error) {
	args := []string{"api"}
	if all {
		args = append(args, "--paginate")
	}
	args = append(args, fmt.Sprintf("repos/%s/activity?per_page=100", repo),
		"--jq", `.[] | select(.activity_type == "push" or .activity_type == "force_push" or .activity_type == "branch_creation") | "\(.after) \(.timestamp)"`)
	b, err := gh(args...)
	if err != nil {
		return nil, fmt.Errorf("github activity %s: %w", repo, err)
	}
	out := map[string]time.Time{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		sha, ts, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		at, err := time.Parse(time.RFC3339, ts)
		if err != nil {
			continue
		}
		if old, ok := out[sha]; !ok || at.Before(old) {
			out[sha] = at
		}
	}
	return out, nil
}
