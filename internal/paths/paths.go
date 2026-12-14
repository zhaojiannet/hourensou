// Package paths 找项目根目录和插件数据目录。
package paths

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ProjectRoot 返回 dir 所属项目的根目录：git 主仓库的根，worktree 和子目录都归到主仓库。
// 不在 git 里时返回 dir 本身，inGit 为 false。
func ProjectRoot(dir string) (root string, inGit bool) {
	dir = Clean(dir)
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return dir, false
	}
	common := Clean(strings.TrimSpace(string(out)))
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common), true
	}
	// 子模块的 common dir 在上级仓库的 .git/modules 下，按子模块自己的工作区算
	out, err = exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return dir, false
	}
	return Clean(strings.TrimSpace(string(out))), true
}

// Clean 返回解析过符号链接的绝对路径，macOS 上 /tmp 和 /private/tmp 才能算同一个目录。
func Clean(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

const pointerName = ".data-dir"

// ClaudeDir 是 Claude Code 的配置目录：先看 CLAUDE_CONFIG_DIR，没有就是 ~/.claude。
func ClaudeDir() (string, error) {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// ServePID 是页面服务记进程号的文件。
func ServePID(dataDir string) string { return filepath.Join(dataDir, "serve.pid") }

// ServeLog 是页面服务的日志，设置页的「最近的整理」也从这里读。
func ServeLog(dataDir string) string { return filepath.Join(dataDir, "serve.log") }

// Uploads 放反馈附带的图片，hourensou inbox 把这里的绝对路径给 Claude 读。
func Uploads(dataDir string) string { return filepath.Join(dataDir, "uploads") }

// DataDir 先看 CLAUDE_PLUGIN_DATA，没有就读 RememberDataDir 记下的位置。
func DataDir() (string, error) {
	if d := os.Getenv("CLAUDE_PLUGIN_DATA"); d != "" {
		return d, nil
	}
	p, err := pointerPath()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(p)
	if err != nil || strings.TrimSpace(string(b)) == "" {
		return "", errors.New("data directory unknown: start a Claude Code session with the hourensou plugin enabled first")
	}
	return strings.TrimSpace(string(b)), nil
}

// RememberDataDir 把数据目录记在程序旁边，给环境里没有 CLAUDE_PLUGIN_DATA 的调用方（Bash 工具里的 Claude）用。
func RememberDataDir(dir string) error {
	p, err := pointerPath()
	if err != nil {
		return err
	}
	if b, err := os.ReadFile(p); err == nil && strings.TrimSpace(string(b)) == dir {
		return nil
	}
	return os.WriteFile(p, []byte(dir+"\n"), 0o600)
}

func pointerPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return filepath.Join(filepath.Dir(exe), pointerName), nil
}
