package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// Proc 是一个 Claude 进程当前对应的会话。/clear 之后进程不变、会话号变，SessionStart 钩子会更新这一行。
type Proc struct {
	PID     int
	Started string
	Session string
	Project string
}

func (s *Store) RegisterProc(pid int, started, session, project string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 同一个进程换了会话（/clear、/resume），原来的会话再也没有进程可查，记下来等收尾
	if _, err := tx.Exec(`INSERT INTO meta (key, value) SELECT ? || session, '' FROM claude_procs WHERE pid = ? AND session != ?
ON CONFLICT (key) DO NOTHING`, metaClose, pid, session); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM meta WHERE key = ?`, metaClose+session); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO claude_procs (pid, started, session, project) VALUES (?, ?, ?, ?)
ON CONFLICT (pid) DO UPDATE SET started = excluded.started, session = excluded.session, project = excluded.project`,
		pid, started, session, project); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO sessions (id, project, started_at) VALUES (?, ?, ?)
ON CONFLICT (id) DO UPDATE SET project = excluded.project`, session, project, s.now()); err != nil {
		return err
	}
	return tx.Commit()
}

// Procs 是登记过的各会话的 Claude 进程。
func (s *Store) Procs() ([]Proc, error) {
	rows, err := s.db.Query(`SELECT pid, started, session, project FROM claude_procs ORDER BY pid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Proc
	for rows.Next() {
		var p Proc
		if err := rows.Scan(&p.PID, &p.Started, &p.Session, &p.Project); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ForgetSession 删掉会话的进程登记：会话关了、收尾整理过，不用再看它的进程还在不在。
func (s *Store) ForgetSession(session string) error {
	if err := s.CancelClose(session); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM claude_procs WHERE session = ?`, session)
	return err
}

func (s *Store) ForgetProc(pid int) error {
	_, err := s.db.Exec(`DELETE FROM claude_procs WHERE pid = ?`, pid)
	return err
}

func (s *Store) SessionProject(session string) (string, error) {
	var p string
	err := s.db.QueryRow(`SELECT project FROM sessions WHERE id = ?`, session).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return p, err
}

const metaClose = "close "

func (s *Store) QueueClose(session string) error {
	return s.SetMeta(metaClose+session, "")
}

func (s *Store) CancelClose(session string) error {
	_, err := s.db.Exec(`DELETE FROM meta WHERE key = ?`, metaClose+session)
	return err
}

func (s *Store) QueuedCloses() ([]string, error) {
	rows, err := s.db.Query(`SELECT substr(key, ?) FROM meta WHERE key LIKE ? ORDER BY key`, len(metaClose)+1, metaClose+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) ProcByPID(pid int) (Proc, bool, error) {
	var p Proc
	err := s.db.QueryRow(`SELECT pid, started, session, project FROM claude_procs WHERE pid = ?`, pid).
		Scan(&p.PID, &p.Started, &p.Session, &p.Project)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

// RecordReply 记下会话的一次回复，返回这个会话的回复次数。
func (s *Store) RecordReply(session, project, text string) (replies int, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := s.now()
	if _, err = tx.Exec(`INSERT INTO records (session, at, text) VALUES (?, ?, ?)`, session, now, text); err != nil {
		return
	}
	if _, err = tx.Exec(`INSERT INTO sessions (id, project, started_at, replies) VALUES (?, ?, ?, 1)
ON CONFLICT (id) DO UPDATE SET replies = replies + 1`, session, project, now); err != nil {
		return
	}
	if err = tx.QueryRow(`SELECT replies FROM sessions WHERE id = ?`, session).Scan(&replies); err != nil {
		return
	}
	err = tx.Commit()
	return
}

func (s *Store) PruneRecords(before int64) error {
	_, err := s.db.Exec(`DELETE FROM records WHERE at < ?`, before)
	return err
}

// Projects 返回出现过的项目根目录：建过任务的，或开过会话的。
func (s *Store) Projects() ([]string, error) {
	rows, err := s.db.Query(`SELECT project FROM tasks UNION SELECT project FROM sessions WHERE project != '' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// LastUpdate 是页面上能看到的任务最后一次改动的时间，页面顶部的「更新于」用它。
// 不公开的任务和 exclude 里的项目不算，否则别人能从这个时间看出它们有动静。
func (s *Store) LastUpdate(exclude []string) (int64, error) {
	// nil 会编成 null，json_each 对它返回一行 NULL，NOT IN 遇到 NULL 就全部不匹配
	if exclude == nil {
		exclude = []string{}
	}
	ex, err := json.Marshal(exclude)
	if err != nil {
		return 0, err
	}
	var t int64
	err = s.db.QueryRow(`SELECT COALESCE(MAX(updated_at), 0) FROM tasks
WHERE private = 0 AND project NOT IN (SELECT value FROM json_each(?))`, string(ex)).Scan(&t)
	return t, err
}

type Record struct {
	Session string
	At      int64
	Text    string
}

// Records 返回某个项目里各会话 since 之后的回复，按时间先后。
func (s *Store) Records(project string, since int64) ([]Record, error) {
	rows, err := s.db.Query(`SELECT r.session, r.at, r.text FROM records r JOIN sessions s ON s.id = r.session
WHERE s.project = ? AND r.at >= ? AND r.text != '' ORDER BY r.at, r.id`, project, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.Session, &r.At, &r.Text); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type SessionReplies struct {
	Session string
	Project string
	Tasks   []int64
	Replies []Record
}

func (s *Store) OpenTaskReplies(project string, limit int) ([]SessionReplies, error) {
	rows, err := s.db.Query(`SELECT ts.session, COALESCE(s.project, ''), ts.task_id FROM task_sessions ts
JOIN tasks t ON t.id = ts.task_id LEFT JOIN sessions s ON s.id = ts.session
WHERE t.project = ? AND t.status NOT IN ('done', 'cancelled') ORDER BY ts.session, ts.task_id`, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionReplies
	for rows.Next() {
		var session, root string
		var id int64
		if err := rows.Scan(&session, &root, &id); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].Session != session {
			out = append(out, SessionReplies{Session: session, Project: root})
		}
		last := &out[len(out)-1]
		last.Tasks = append(last.Tasks, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Replies, err = s.LastReplies(out[i].Session, limit); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) LastReplies(session string, limit int) ([]Record, error) {
	rows, err := s.db.Query(`SELECT session, at, text FROM records WHERE session = ? AND text != '' ORDER BY id DESC LIMIT ?`, session, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.Session, &r.At, &r.Text); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	slices.Reverse(out)
	return out, rows.Err()
}

func (s *Store) PrivateSessions() ([]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT ts.session FROM task_sessions ts JOIN tasks t ON t.id = ts.task_id WHERE t.private = 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *Store) SessionTaskIDs(session string) (map[int64]bool, error) {
	rows, err := s.db.Query(`SELECT task_id FROM task_sessions WHERE session = ?`, session)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}
