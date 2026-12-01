package store

import (
	"fmt"
	"slices"
)

// Check 是任务上一种检查最近一次的结果。没跑过的检查不存，不是每件事都要审查、跑 e2e
type Check struct {
	TaskID int64
	Kind   string
	Result string
	At     int64
	Note   string
}

const (
	CheckReview = "review"
	CheckE2E    = "e2e"
	CheckPass   = "pass"
	CheckFail   = "fail"
)

var (
	CheckKinds   = []string{CheckReview, CheckE2E}
	CheckResults = []string{CheckPass, CheckFail}
)

func (s *Store) SetCheck(c Check) error {
	if !slices.Contains(CheckKinds, c.Kind) || !slices.Contains(CheckResults, c.Result) {
		return fmt.Errorf("unknown check %s=%s", c.Kind, c.Result)
	}
	if c.At == 0 {
		c.At = s.now()
	}
	_, err := s.db.Exec(`INSERT INTO task_checks (task_id, kind, result, at, note) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (task_id, kind) DO UPDATE SET result = excluded.result, at = excluded.at, note = excluded.note`,
		c.TaskID, c.Kind, c.Result, c.At, c.Note)
	return err
}

// Checks 按任务号分组，每组里审查在前、e2e 在后
func (s *Store) Checks() (map[int64][]Check, error) {
	rows, err := s.db.Query(`SELECT task_id, kind, result, at, note FROM task_checks ORDER BY task_id, kind DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]Check{}
	for rows.Next() {
		var c Check
		if err := rows.Scan(&c.TaskID, &c.Kind, &c.Result, &c.At, &c.Note); err != nil {
			return nil, err
		}
		out[c.TaskID] = append(out[c.TaskID], c)
	}
	return out, rows.Err()
}
