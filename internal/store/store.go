// Package store 管 SQLite 里的任务、留言、会话和回复记录。
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db  *sql.DB
	Now func() time.Time
}

// Open 打开数据库并补齐表结构。钩子、页面服务、命令行是不同进程同时写，
// 所以开 WAL、等锁 5 秒，事务一开始就拿写锁（_txlock=immediate），避免读后再升级写锁时报 busy。
func Open(path string) (*Store, error) {
	dsn := path + "?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=1&_synchronous=NORMAL&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, Now: time.Now}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", path, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) now() int64 { return s.Now().Unix() }

var migrations = []string{`
CREATE TABLE tasks (
  id INTEGER PRIMARY KEY,
  project TEXT NOT NULL,
  title TEXT NOT NULL,
  status TEXT NOT NULL,
  progress INTEGER NOT NULL DEFAULT 0,
  wait_task INTEGER REFERENCES tasks(id),
  wait_note TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT '',
  requester TEXT NOT NULL DEFAULT '',
  private INTEGER NOT NULL DEFAULT 0,
  cancel_reason TEXT NOT NULL DEFAULT '',
  plan_start TEXT NOT NULL DEFAULT '',
  due TEXT NOT NULL DEFAULT '',
  due_first TEXT NOT NULL DEFAULT '',
  due_changes INTEGER NOT NULL DEFAULT 0,
  started_at INTEGER NOT NULL DEFAULT 0,
  done_at INTEGER NOT NULL DEFAULT 0,
  last_session TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX tasks_project ON tasks(project);
CREATE TABLE task_logs (
  id INTEGER PRIMARY KEY,
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  at INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT '',
  due TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT ''
);
CREATE INDEX task_logs_task ON task_logs(task_id, at);
CREATE TABLE task_commits (
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  sha TEXT NOT NULL,
  PRIMARY KEY (task_id, sha)
);
CREATE TABLE task_sessions (
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  session TEXT NOT NULL,
  PRIMARY KEY (task_id, session)
);
CREATE INDEX task_sessions_session ON task_sessions(session);
CREATE TABLE messages (
  id INTEGER PRIMARY KEY,
  task_id INTEGER REFERENCES tasks(id),
  project TEXT NOT NULL DEFAULT '',
  body TEXT NOT NULL,
  want_by TEXT NOT NULL DEFAULT '',
  urgency TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  notified_session TEXT NOT NULL DEFAULT '',
  delivered_session TEXT NOT NULL DEFAULT '',
  delivered_at INTEGER NOT NULL DEFAULT 0,
  reply TEXT NOT NULL DEFAULT '',
  replied_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE sessions (
  id TEXT PRIMARY KEY,
  project TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  replies INTEGER NOT NULL DEFAULT 0,
  nagged INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE claude_procs (
  pid INTEGER PRIMARY KEY,
  started TEXT NOT NULL,
  session TEXT NOT NULL,
  project TEXT NOT NULL,
  monitor_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE records (
  id INTEGER PRIMARY KEY,
  session TEXT NOT NULL,
  at INTEGER NOT NULL,
  text TEXT NOT NULL
);
CREATE INDEX records_at ON records(at);
`, `
ALTER TABLE tasks ADD COLUMN auto_done INTEGER NOT NULL DEFAULT 0;
`, `
CREATE TABLE transcripts (
  path TEXT PRIMARY KEY,
  offset INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE TABLE meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
`, `
ALTER TABLE tasks ADD COLUMN updated_by TEXT NOT NULL DEFAULT '';
CREATE TABLE corrections (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  before TEXT NOT NULL,
  after TEXT NOT NULL,
  note TEXT NOT NULL DEFAULT ''
);
`, `
CREATE TABLE pushes (
  project TEXT NOT NULL,
  sha TEXT NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (project, sha)
);
CREATE TABLE builds (
  project TEXT NOT NULL,
  id TEXT NOT NULL,
  at INTEGER NOT NULL,
  outcome TEXT NOT NULL,
  sha TEXT NOT NULL,
  PRIMARY KEY (project, id)
);
`, `
ALTER TABLE tasks ADD COLUMN stage TEXT NOT NULL DEFAULT '';
UPDATE tasks SET started_at = COALESCE((SELECT MIN(at) FROM task_logs l
  WHERE l.task_id = tasks.id AND l.status IN ('doing', 'waiting', 'done')), created_at)
WHERE started_at = 0 AND status IN ('doing', 'waiting', 'done');
UPDATE tasks SET status = 'doing',
stage = CASE
  WHEN auto_done = 1 AND wait_note = '等推送' THEN 'push'
  WHEN auto_done = 1 AND wait_note = 'Cloudflare 构建失败' THEN 'failed'
  WHEN auto_done = 1 THEN 'deploy'
  WHEN wait_task IS NOT NULL THEN ''
  WHEN wait_note LIKE '%提交%' THEN 'commit'
  WHEN wait_note LIKE '%确认%' OR wait_note LIKE '%验证%' THEN 'verify'
  ELSE '' END,
wait_note = CASE
  WHEN auto_done = 1 THEN ''
  WHEN wait_task IS NOT NULL THEN wait_note
  WHEN wait_note LIKE '%提交%' OR wait_note LIKE '%确认%' OR wait_note LIKE '%验证%' THEN ''
  ELSE wait_note END
WHERE status = 'waiting';
UPDATE task_logs SET status = 'doing' WHERE status = 'waiting';
CREATE TABLE task_checks (
  task_id INTEGER NOT NULL REFERENCES tasks(id),
  kind TEXT NOT NULL,
  result TEXT NOT NULL,
  at INTEGER NOT NULL,
  note TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (task_id, kind)
);
`, `
CREATE TABLE translations (
  key TEXT NOT NULL,
  lang TEXT NOT NULL,
  text TEXT NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (key, lang)
);
`, `
ALTER TABLE messages DROP COLUMN notified_session;
ALTER TABLE claude_procs DROP COLUMN monitor_at;
`, `
CREATE TABLE visits (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  ip TEXT NOT NULL,
  path TEXT NOT NULL,
  ua TEXT NOT NULL
);
CREATE INDEX visits_ip ON visits(ip, at);
CREATE INDEX visits_at ON visits(at);
`, `
UPDATE tasks SET source = CASE WHEN source != '' THEN source || ' · ' || requester ELSE requester END WHERE requester != '';
ALTER TABLE tasks DROP COLUMN requester;
`, `
ALTER TABLE task_commits ADD COLUMN lines INTEGER;
`, `
CREATE TABLE task_loads (
  task_id INTEGER PRIMARY KEY REFERENCES tasks(id),
  level INTEGER NOT NULL,
  done_at INTEGER NOT NULL
);
`, `
ALTER TABLE task_commits ADD COLUMN root TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE tasks ADD COLUMN follows INTEGER REFERENCES tasks(id);
`, `
-- DeleteProject 也直接删 messages，图片记录靠级联跟着删；磁盘上的文件由 web 包的 sweepImages 按这张表清
CREATE TABLE message_images (
  id INTEGER PRIMARY KEY,
  message_id INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  file TEXT NOT NULL,
  cleared_at INTEGER NOT NULL DEFAULT 0,
  UNIQUE (message_id, file)
);
CREATE INDEX message_images_file ON message_images(file);
`, `
ALTER TABLE messages ADD COLUMN ip TEXT NOT NULL DEFAULT '';
`, `
ALTER TABLE tasks ADD COLUMN todo TEXT NOT NULL DEFAULT '';
`}

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 在写锁里读版本号，两个进程同时第一次打开时，后到的会看到已经建好的版本
	var v int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v >= len(migrations) {
		return nil
	}
	for i := v; i < len(migrations); i++ {
		if _, err := tx.Exec(migrations[i]); err != nil {
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations))); err != nil {
		return err
	}
	return tx.Commit()
}

// CheckDate 接受空字符串（表示不填）或 YYYY-MM-DD。
func CheckDate(d string) error {
	if d == "" {
		return nil
	}
	if _, err := time.Parse(time.DateOnly, d); err != nil {
		return fmt.Errorf("invalid date %q, want YYYY-MM-DD", d)
	}
	return nil
}

func trim(p *string) string { return strings.TrimSpace(*p) }
