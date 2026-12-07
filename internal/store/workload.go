package store

import "fmt"

// Workload 是任务的工作量：Level 是模型给完成的任务定的 1–5 级，0 表示还没定；
// Logs、Lines 是有内容的进展条数和关联提交改动的行数，页面上跟级别一起显示。
type Workload struct {
	Level int
	Logs  int
	Lines int
}

// PendingCommit 是还没统计改动行数的提交，Root 是它所在的仓库。
type PendingCommit struct {
	TaskID int64
	Root   string
	SHA    string
}

// NoLines 记在找不到提交的行上（仓库不在这台机器、提交已被改写），以后不再去找。
const NoLines = -1

// PendingCommits 列出 task_commits 里 lines 还是空的提交。
func (s *Store) PendingCommits() ([]PendingCommit, error) {
	rows, err := s.db.Query(`SELECT c.task_id, COALESCE(NULLIF(c.root, ''), t.project), c.sha FROM task_commits c JOIN tasks t ON t.id = c.task_id WHERE c.lines IS NULL ORDER BY c.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingCommit
	for rows.Next() {
		var p PendingCommit
		if err := rows.Scan(&p.TaskID, &p.Root, &p.SHA); err != nil {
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

// Workloads 按任务汇总级别、进展条数和改动行数，只含至少有一样的任务。
// 级别只认这次完成时定的：任务重新打开再完成后 done_at 变了，旧级别不算。
func (s *Store) Workloads() (map[int64]Workload, error) {
	rows, err := s.db.Query(`SELECT id, level, logs, lines FROM (
  SELECT t.id,
    COALESCE((SELECT d.level FROM task_loads d WHERE d.task_id = t.id AND d.done_at = t.done_at AND t.status = 'done'), 0) AS level,
    (SELECT COUNT(*) FROM task_logs l WHERE l.task_id = t.id AND l.text != '') AS logs,
    (SELECT COALESCE(SUM(c.lines), 0) FROM task_commits c WHERE c.task_id = t.id AND c.lines > 0) AS lines
  FROM tasks t) WHERE level > 0 OR logs > 0 OR lines > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]Workload{}
	for rows.Next() {
		var id int64
		var w Workload
		if err := rows.Scan(&id, &w.Level, &w.Logs, &w.Lines); err != nil {
			return nil, err
		}
		out[id] = w
	}
	return out, rows.Err()
}

// Unrated 返回已完成、这次完成还没定级的任务，先完成的在前。
func (s *Store) Unrated() ([]Task, error) {
	return s.tasks(`SELECT ` + taskCols + ` FROM tasks t WHERE status = 'done'
AND NOT EXISTS (SELECT 1 FROM task_loads d WHERE d.task_id = t.id AND d.done_at = t.done_at) ORDER BY done_at, id`)
}

// SetLoad 记下任务在 doneAt 那次完成时定的级别。
func (s *Store) SetLoad(taskID int64, level int, doneAt int64) error {
	if level < 1 || level > 5 {
		return fmt.Errorf("load level %d out of 1-5", level)
	}
	_, err := s.db.Exec(`INSERT INTO task_loads (task_id, level, done_at) VALUES (?, ?, ?)
ON CONFLICT (task_id) DO UPDATE SET level = excluded.level, done_at = excluded.done_at`, taskID, level, doneAt)
	return err
}

// TaskSessions 返回任务关联的会话号。
func (s *Store) TaskSessions(taskID int64) ([]string, error) {
	return column[string](s, `SELECT session FROM task_sessions WHERE task_id = ? ORDER BY rowid`, taskID)
}

// TasksOfSession 返回会话关联的所有任务号，不管状态。
func (s *Store) TasksOfSession(session string) ([]int64, error) {
	return column[int64](s, `SELECT task_id FROM task_sessions WHERE session = ? ORDER BY task_id`, session)
}

func column[T any](s *Store, q string, args ...any) ([]T, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var v T
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// SessionLogs 返回这个会话关联的所有任务的进展，按时间先后，定级时按它把会话时长分给各任务。
func (s *Store) SessionLogs(session string) ([]Log, error) {
	return s.logs(`SELECT task_id, at, status, due, text FROM task_logs
WHERE text != '' AND task_id IN (SELECT task_id FROM task_sessions WHERE session = ?) ORDER BY at, id`, session)
}
