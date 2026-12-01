// Package proc 找当前进程所属的 Claude 进程，判断它还在不在。
package proc

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Info 用进程号加启动时间认一个进程，进程号被复用时启动时间不同。
type Info struct {
	PID     int
	Started string
}

// ClaudeAncestor 往上找第一个名为 claude 的祖先进程。钩子、监视器、Bash 工具里的命令都是它的后代。
func ClaudeAncestor() (Info, error) {
	pid := os.Getppid()
	for i := 0; i < 32 && pid > 1; i++ {
		ppid, started, comm, err := ps(pid)
		if err != nil {
			return Info{}, err
		}
		if filepath.Base(comm) == "claude" {
			return Info{PID: pid, Started: started}, nil
		}
		pid = ppid
	}
	return Info{}, errors.New("no claude ancestor process")
}

func Alive(i Info) bool {
	_, started, comm, err := ps(i.PID)
	return err == nil && started == i.Started && filepath.Base(comm) == "claude"
}

// Comm 返回进程的程序名，进程不存在时返回空字符串。
func Comm(pid int) string {
	_, _, comm, err := ps(pid)
	if err != nil {
		return ""
	}
	return filepath.Base(comm)
}

func ps(pid int) (ppid int, started, comm string, err error) {
	cmd := exec.Command("ps", "-o", "ppid=,lstart=,comm=", "-p", strconv.Itoa(pid))
	// lstart 的格式随语言设置变，固定成 C 才能前后比较
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return 0, "", "", fmt.Errorf("ps %d: %w", pid, err)
	}
	// 形如 "  71645 Tue Dec  1 10:00:00 2026 claude"，lstart 固定 5 段
	f := strings.Fields(string(out))
	if len(f) < 7 {
		return 0, "", "", fmt.Errorf("ps %d: unexpected output %q", pid, out)
	}
	ppid, err = strconv.Atoi(f[0])
	if err != nil {
		return 0, "", "", fmt.Errorf("ps %d: %w", pid, err)
	}
	return ppid, strings.Join(f[1:6], " "), strings.Join(f[6:], " "), nil
}
