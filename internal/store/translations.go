package store

import (
	"crypto/sha256"
	"encoding/hex"
)

// TextKey 是一段原文在翻译表里的键。按内容算，原文一改键就变，旧译文自然不再用到。
func TextKey(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// Translations 返回某种语言的全部译文，键是 TextKey(原文)。
func (s *Store) Translations(lang string) (map[string]string, error) {
	rows, err := s.db.Query(`SELECT key, text FROM translations WHERE lang = ?`, lang)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, t string
		if err := rows.Scan(&k, &t); err != nil {
			return nil, err
		}
		out[k] = t
	}
	return out, rows.Err()
}

// SaveTranslations 存一批译文，texts 的键是 TextKey(原文)。
func (s *Store) SaveTranslations(lang string, texts map[string]string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := s.now()
	for k, t := range texts {
		if _, err := tx.Exec(`INSERT INTO translations (key, lang, text, at) VALUES (?, ?, ?, ?)
ON CONFLICT (key, lang) DO UPDATE SET text = excluded.text, at = excluded.at`, k, lang, t, at); err != nil {
			return err
		}
	}
	return tx.Commit()
}
