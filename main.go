// hourensou 记录 Claude 会话里的工作进度，生成一个只读的进度页，收集看页面的人写的反馈。
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/proc"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// build 由 scripts/build.sh 用 -ldflags 写入。SessionStart、Stop 钩子拿它判断跑着的页面服务是不是旧程序。
var build = "dev"

var usage = `usage:
  hourensou task list [--all]
  hourensou task show <id>
  hourensou task add --title TEXT [--status S] [--stage G] [--progress N] [--due DATE] [--start DATE]
                     [--wait-task ID | --wait TEXT] [--todo TEXT] [--source TEXT] [--private] [--log TEXT] [--commit SHA]...
                     [--on YYYY-MM-DD]
  hourensou task update <id> [same flags as add] [--no-wait] [--public] [--reason TEXT]
  hourensou task log <id> TEXT
  hourensou inbox
  hourensou inbox ack <id>...
  hourensou inbox reply <id> TEXT
  hourensou config
  hourensou config port <n>
  hourensou config exclude add|remove <dir>
  hourensou config name <dir> <name>
  hourensou config password on|off
  hourensou serve
  hourensou hook session-start|prompt|stop|commit|session-end
  hourensou version

status: ` + strings.Join(store.StatusNames(), " | ") + `
stage:  ` + strings.Join(store.Stages, " | ") + `   (doing only, or verify on a started planned/scheduled task; push/deploy are set by hourensou itself)
wait:   --wait-task / --wait mark a doing task as blocked; --no-wait clears it
todo:   the next step the user has to do on a doing task; --todo "" clears it
dates:  YYYY-MM-DD`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "hourensou:", err)
		os.Exit(1)
	}
}

var errUsage = errors.New(usage)

func run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	switch args[0] {
	case "task":
		return cmdTask(args[1:])
	case "inbox":
		return cmdInbox(args[1:])
	case "config":
		return cmdConfig(args[1:])
	case "serve":
		return cmdServe(args[1:])
	case "hook":
		return cmdHook(args[1:])
	case "version":
		fmt.Println(build)
		return nil
	case "help", "-h", "--help":
		fmt.Println(usage)
		return nil
	}
	return errUsage
}

type env struct {
	dataDir string
	cfg     config.Config
	st      *store.Store
	claude  func() (proc.Info, error) // 测试里换掉，容器里没有 Claude 进程
	// skip 判断哪些目录里的会话钩子不记，测试里换掉（测试的临时目录本身就在 /tmp 下）
	skip func(dir string) bool
}

func openEnv() (*env, error) {
	dir, err := paths.DataDir()
	if err != nil {
		return nil, err
	}
	return openEnvAt(dir)
}

func openEnvAt(dir string) (*env, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(filepath.Join(dir, "hourensou.db"))
	if err != nil {
		return nil, err
	}
	return &env{dataDir: dir, cfg: cfg, st: st, claude: proc.ClaudeAncestor, skip: scratch}, nil
}

func (e *env) close() { e.st.Close() }

// session 返回调用方所在的 Claude 会话。先按 Claude 进程号查 SessionStart 记下的会话号：
// 环境变量 CLAUDE_CODE_SESSION_ID 在 /clear 后不一定更新，查不到时才用它。
func (e *env) session() (id, project string) {
	if p, err := e.claude(); err == nil {
		if pr, ok, _ := e.st.ProcByPID(p.PID); ok && pr.Started == p.Started {
			return pr.Session, pr.Project
		}
	}
	return os.Getenv("CLAUDE_CODE_SESSION_ID"), ""
}

// project 返回当前目录所属的项目。不在 git 里时用会话开始时的项目，跟 SessionStart 记的一致。
func (e *env) project() (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	root, inGit := paths.ProjectRoot(wd)
	if inGit {
		return root, nil
	}
	if _, p := e.session(); p != "" {
		return p, nil
	}
	return root, nil
}
