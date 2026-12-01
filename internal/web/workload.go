package web

import (
	"math"
	"slices"

	"github.com/zhaojiannet/hourensou/internal/store"
)

// countCommitLines 给还没统计的提交算改动行数，结果存进库里，每个提交只算一次。
// 库里只记了提交号没记仓库，先在任务所在项目里找，找不到再试其他项目（提交可能在会话改过的别的仓库里）。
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
		n := store.NoLines
		for _, r := range append([]string{p.Project}, roots...) {
			if lines, err := s.commitLines(r, p.SHA); err == nil {
				n = lines
				break
			}
		}
		if err := s.st.SetCommitLines(p.TaskID, p.SHA, n); err != nil {
			return err
		}
	}
	return nil
}

// workload 把进展条数和改动行数折成 1–5 级。两个数都按对数刻度换算：
// 1 条进展、10 行改动算 1 级，30 条、3000 行算满 5 级，几行到几百行的差别比几千行到上万行大。
// 有改动行数时两边各占一半；没有提交的任务（调研、排查、沟通）只看进展，不因为没写代码被压低。
func workload(w store.Workload) int {
	score := scale(w.Logs, 1, 30)
	if w.Lines > 0 {
		score = (score + scale(w.Lines, 10, 3000)) / 2
	}
	return int(math.Round(score))
}

// scale 把 x 按对数刻度映射到 1–5：不到 lo 算 1，到 hi 及以上算 5。
func scale(x, lo, hi int) float64 {
	if x <= lo {
		return 1
	}
	return 1 + 4*min(1, math.Log(float64(x)/float64(lo))/math.Log(float64(hi)/float64(lo)))
}

func (sn *snapshot) load(l *Lang, id int64) (int, string) {
	w, ok := sn.loads[id]
	if !ok {
		return 0, ""
	}
	n := workload(w)
	if w.Lines > 0 {
		return n, l.T("load_title_lines", "n", n, "logs", w.Logs, "lines", w.Lines)
	}
	return n, l.T("load_title", "n", n, "logs", w.Logs)
}

var loadClasses = [...]string{"",
	"text-load-1 dark:text-load-dark-1", "text-load-2 dark:text-load-dark-2", "text-load-3 dark:text-load-dark-3",
	"text-load-4 dark:text-load-dark-4", "text-load-5 dark:text-load-dark-5"}

func loadClass(n int) string { return loadClasses[n] }
