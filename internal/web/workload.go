package web

import (
	"errors"
	"slices"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// CountLines 给定级循环用：定级前把各任务提交的改动行数补算好，不必等有人打开页面。
func (s *Server) CountLines() error {
	tasks, err := s.st.Tasks("")
	if err != nil {
		return err
	}
	return s.countCommitLines(tasks)
}

// countCommitLines 给还没统计的提交算改动行数，结果存进库里，存过的不重算；本机缺文件内容的（activity.ErrNoContent）不存，下次再算。
// 先在提交记下的仓库里找；root 列为空的记录按任务所在项目算，提交可能其实在会话改过的别的仓库里，找不到再试其他项目。
func (s *Server) countCommitLines(tasks []store.Task) error {
	pend, err := s.st.PendingCommits()
	if err != nil || len(pend) == 0 {
		return err
	}
	var roots []string
	for _, t := range tasks {
		if !slices.Contains(roots, t.Project) {
			roots = append(roots, t.Project)
		}
	}
	for _, p := range pend {
		n, missing := store.NoLines, false
		for _, r := range append([]string{p.Root}, roots...) {
			lines, err := s.commitLines(r, p.SHA)
			if missing = errors.Is(err, activity.ErrNoContent); err == nil {
				n = lines
			}
			if err == nil || missing {
				break
			}
		}
		if missing {
			continue
		}
		if err := s.st.SetCommitLines(p.TaskID, p.SHA, n); err != nil {
			return err
		}
	}
	return nil
}

func (sn *snapshot) load(l *Lang, id int64) (int, string) {
	w := sn.loads[id]
	n := w.Level
	if n == 0 {
		return 0, ""
	}
	if w.Lines > 0 {
		return n, l.T("load_title_lines", "n", n, "logs", w.Logs, "lines", w.Lines)
	}
	return n, l.T("load_title", "n", n, "logs", w.Logs)
}

var loadClasses = [...]string{"",
	"text-load-1 dark:text-load-dark-1", "text-load-2 dark:text-load-dark-2", "text-load-3 dark:text-load-dark-3",
	"text-load-4 dark:text-load-dark-4", "text-load-5 dark:text-load-dark-5", "text-load-6 dark:text-load-dark-6"}

func loadClass(n int) string { return loadClasses[n] }
