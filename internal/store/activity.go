package store

import (
	"time"
)

// 推送、构建记录在 GitHub、Cloudflare、本机 git 那边只保留 30 到 90 天，拉到的都存在这里，总数才能一直累加。

// SavePushes 存一批推送：提交哈希到推送时间。同一个提交以最早的推送时间为准。
func (s *Store) SavePushes(project string, pushes map[string]time.Time) error {
	if len(pushes) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for sha, at := range pushes {
		if _, err := tx.Exec(`INSERT INTO pushes (project, sha, at) VALUES (?, ?, ?)
ON CONFLICT (project, sha) DO UPDATE SET at = min(at, excluded.at)`, project, sha, at.Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Pushes(project string) ([]time.Time, error) {
	rows, err := s.db.Query(`SELECT at FROM pushes WHERE project = ?`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []time.Time
	for rows.Next() {
		var at int64
		if err := rows.Scan(&at); err != nil {
			return nil, err
		}
		out = append(out, time.Unix(at, 0))
	}
	return out, rows.Err()
}

type BuildRec struct {
	ID      string
	At      time.Time
	Outcome string
	Commit  string
}

// SaveBuilds 存一批构建。构建中的记录之后会变成成功或失败，按编号覆盖。
func (s *Store) SaveBuilds(project string, builds []BuildRec) error {
	if len(builds) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, b := range builds {
		if _, err := tx.Exec(`INSERT INTO builds (project, id, at, outcome, sha) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (project, id) DO UPDATE SET at = excluded.at, outcome = excluded.outcome, sha = excluded.sha`,
			project, b.ID, b.At.Unix(), b.Outcome, b.Commit); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Builds(project string) ([]BuildRec, error) {
	rows, err := s.db.Query(`SELECT id, at, outcome, sha FROM builds WHERE project = ? ORDER BY at`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BuildRec
	for rows.Next() {
		var b BuildRec
		var at int64
		if err := rows.Scan(&b.ID, &at, &b.Outcome, &b.Commit); err != nil {
			return nil, err
		}
		b.At = time.Unix(at, 0)
		out = append(out, b)
	}
	return out, rows.Err()
}

// PushedHeads 返回项目每次推送的最新提交。
func (s *Store) PushedHeads(project string) ([]string, error) {
	rows, err := s.db.Query(`SELECT sha FROM pushes WHERE project = ? ORDER BY at DESC`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return nil, err
		}
		out = append(out, sha)
	}
	return out, rows.Err()
}
