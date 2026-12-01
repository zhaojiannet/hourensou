package store

import (
	"database/sql"
	"errors"
)

// TranscriptOffset 返回会话记录文件已经整理到的位置；ok 为假表示还没见过这个文件。
func (s *Store) TranscriptOffset(path string) (offset int64, ok bool, err error) {
	err = s.db.QueryRow(`SELECT offset FROM transcripts WHERE path = ?`, path).Scan(&offset)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return offset, err == nil, err
}

func (s *Store) SetTranscriptOffset(path string, offset int64) error {
	_, err := s.db.Exec(`INSERT INTO transcripts (path, offset, updated_at) VALUES (?, ?, ?)
		ON CONFLICT (path) DO UPDATE SET offset = excluded.offset, updated_at = excluded.updated_at`, path, offset, s.now())
	return err
}

// Meta 读一个程序自己用的设置，没有时返回空字符串。
func (s *Store) Meta(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func (s *Store) SetMeta(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
