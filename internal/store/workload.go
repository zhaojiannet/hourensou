package store

// Workload 是估任务工作量用的痕迹：有内容的进展条数，和关联提交改动的行数。
type Workload struct {
	Logs  int
	Lines int
}

// PendingCommit 是还没统计改动行数的提交。
type PendingCommit struct {
	TaskID  int64
	Project string
	SHA     string
}

// NoLines 记在找不到提交的行上（仓库不在这台机器、提交已被改写），以后不再去找。
const NoLines = -1

// PendingCommits 列出 task_commits 里 lines 还是空的提交。
func (s *Store) PendingCommits() ([]PendingCommit, error) {
	rows, err := s.db.Query(`SELECT c.task_id, t.project, c.sha FROM task_commits c JOIN tasks t ON t.id = c.task_id WHERE c.lines IS NULL ORDER BY c.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingCommit
	for rows.Next() {
		var p PendingCommit
		if err := rows.Scan(&p.TaskID, &p.Project, &p.SHA); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) SetCommitLines(taskID int64, sha string, lines int) error {
	_, err := s.db.Exec(`UPDATE task_commits SET lines = ? WHERE task_id = ? AND sha = ?`, lines, taskID, sha)
	return err
}

// Workloads 按任务汇总进展条数和改动行数，只含至少有一样的任务。
func (s *Store) Workloads() (map[int64]Workload, error) {
	rows, err := s.db.Query(`SELECT id, logs, lines FROM (
  SELECT t.id,
    (SELECT COUNT(*) FROM task_logs l WHERE l.task_id = t.id AND l.text != '') AS logs,
    (SELECT COALESCE(SUM(c.lines), 0) FROM task_commits c WHERE c.task_id = t.id AND c.lines > 0) AS lines
  FROM tasks t) WHERE logs > 0 OR lines > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]Workload{}
	for rows.Next() {
		var id int64
		var w Workload
		if err := rows.Scan(&id, &w.Logs, &w.Lines); err != nil {
			return nil, err
		}
		out[id] = w
	}
	return out, rows.Err()
}
