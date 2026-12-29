package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

type Message struct {
	ID               int64
	TaskID           int64
	Project          string
	Body             string
	WantBy           string
	Urgency          string
	CreatedAt        int64
	DeliveredSession string
	DeliveredAt      int64
	Reply            string
	RepliedAt        int64
	Images           []Image
	// IP 是提交反馈的电脑，只在本机打开的页面上显示
	IP string
}

// Image 是反馈附带的一张图。File 是图片目录下的文件名，按内容取哈希，几条反馈贴了同一张图时共用一个文件。
// ClearedAt 不为 0 表示文件已经清理掉，只留记录，页面上显示几张图已清理。
type Image struct {
	File      string
	ClearedAt int64
}

var Urgencies = []string{"normal", "soon", "now"}

const msgCols = `id, COALESCE(task_id, 0), project, body, want_by, urgency, created_at,
delivered_session, delivered_at, reply, replied_at, ip`

func scanMessage(r scanner) (Message, error) {
	var m Message
	err := r.Scan(&m.ID, &m.TaskID, &m.Project, &m.Body, &m.WantBy, &m.Urgency, &m.CreatedAt,
		&m.DeliveredSession, &m.DeliveredAt, &m.Reply, &m.RepliedAt, &m.IP)
	return m, err
}

// AddMessage 存一条反馈。Project 是项目根目录，新需求选「不确定」时为空。
func (s *Store) AddMessage(m Message) (int64, error) {
	if err := m.check(); err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO messages (task_id, project, body, want_by, urgency, created_at, ip) VALUES (NULLIF(?, 0), ?, ?, ?, ?, ?, ?)`,
		m.TaskID, m.Project, strings.TrimSpace(m.Body), m.WantBy, m.Urgency, s.now(), m.IP)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := putImages(tx, id, m.Images); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// putImages 给反馈加上图片，同一条里重复的只留一张；以前清理过的同一张图重新贴上来时恢复成在用
func putImages(tx *sql.Tx, id int64, imgs []Image) error {
	for _, img := range imgs {
		if _, err := tx.Exec(`INSERT INTO message_images (message_id, file) VALUES (?, ?)
ON CONFLICT (message_id, file) DO UPDATE SET cleared_at = 0`, id, img.File); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Message(id int64) (Message, error) {
	m, err := scanMessage(s.db.QueryRow(`SELECT `+msgCols+` FROM messages WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, fmt.Errorf("message #%d: %w", id, ErrNotFound)
	}
	if err != nil {
		return m, err
	}
	one := []Message{m}
	err = s.attachImages(one)
	return one[0], err
}

// attachImages 一次查出这些反馈的图片，按贴上的先后排
func (s *Store) attachImages(msgs []Message) error {
	if len(msgs) == 0 {
		return nil
	}
	at := map[int64]int{}
	args := make([]any, len(msgs))
	for i, m := range msgs {
		at[m.ID], args[i] = i, m.ID
	}
	rows, err := s.db.Query(`SELECT message_id, file, cleared_at FROM message_images WHERE message_id IN (?`+
		strings.Repeat(", ?", len(msgs)-1)+`) ORDER BY id`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var img Image
		if err := rows.Scan(&id, &img.File, &img.ClearedAt); err != nil {
			return err
		}
		msgs[at[id]].Images = append(msgs[at[id]].Images, img)
	}
	return rows.Err()
}

// Messages 返回最近的留言，新的在前。
func (s *Store) Messages(limit int) ([]Message, error) {
	return s.messages(`SELECT `+msgCols+` FROM messages ORDER BY id DESC LIMIT ?`, limit)
}

func (s *Store) TaskMessages(taskID int64) ([]Message, error) {
	return s.messages(`SELECT `+msgCols+` FROM messages WHERE task_id = ? ORDER BY id DESC`, taskID)
}

// Unreplied 按任务统计还没回复的留言数，没挂任务的留言不算。
func (s *Store) Unreplied() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT task_id, count(*) FROM messages WHERE replied_at = 0 AND task_id != 0 GROUP BY task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// Pending 返回还没有会话确认收到的留言，旧的在前。
func (s *Store) Pending() ([]Message, error) {
	return s.messages(`SELECT ` + msgCols + ` FROM messages WHERE delivered_at = 0 ORDER BY id`)
}

// Unlinked 返回 since 以后提的、还没挂到任务上的反馈，最多 limit 条：属于 project 的，加上新需求没选项目的，新的在前。
func (s *Store) Unlinked(project string, since int64, limit int) ([]Message, error) {
	return s.messages(`SELECT `+msgCols+` FROM messages WHERE task_id IS NULL AND (project = ? OR project = '') AND created_at >= ? ORDER BY id DESC LIMIT ?`,
		project, since, limit)
}

// LinkMessage 把还没挂任务的反馈 m 挂到 taskID 上，项目跟着改成任务的项目。已经挂了任务的不改，以人手挂的为准；
// 项目或内容跟 m 不一样了也不改：m 是调模型之前读的，这期间提的人改过，就是按旧内容判断的
func (s *Store) LinkMessage(m Message, taskID int64, project string) error {
	_, err := s.db.Exec(`UPDATE messages SET task_id = ?, project = ? WHERE id = ? AND task_id IS NULL AND project = ? AND body = ?`,
		taskID, project, m.ID, m.Project, m.Body)
	return err
}

func (s *Store) LatestMessageAt() (open, all int64, err error) {
	err = s.db.QueryRow(`SELECT
  COALESCE(MAX(CASE WHEN t.status = ? AND t.done_at >= m.created_at AND m.delivered_at > 0
    THEN 0 ELSE MAX(m.created_at, m.replied_at) END), 0),
  COALESCE(MAX(MAX(m.created_at, m.replied_at)), 0)
FROM messages m LEFT JOIN tasks t ON t.id = m.task_id`, Done).Scan(&open, &all)
	return open, all, err
}

func (s *Store) messages(q string, args ...any) ([]Message, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, s.attachImages(out)
}

// Ack 记下某个会话已经读到这条留言。已经确认过的不再改。
func (s *Store) Ack(id int64, session string) error {
	if _, err := s.Message(id); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE messages SET delivered_session = ?, delivered_at = ? WHERE id = ? AND delivered_at = 0`,
		session, s.now(), id)
	return err
}

// ReadOnPage 记在 delivered_session 里，表示是在本机页面上看到的，不是哪个会话确认的
const ReadOnPage = "page"

// AckAll 把还没确认的留言都记成已读：开发者在本机打开留言页就算看到了
func (s *Store) AckAll(by string) error {
	_, err := s.db.Exec(`UPDATE messages SET delivered_session = ?, delivered_at = ? WHERE delivered_at = 0`, by, s.now())
	return err
}

// Reply 保存给提反馈的人的回复。能回复说明已经读到了，没确认过的顺带记成已送达。
func (s *Store) Reply(id int64, session, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("reply text is required")
	}
	if err := s.Ack(id, session); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE messages SET reply = ?, replied_at = ? WHERE id = ?`, text, s.now(), id)
	return err
}

// check 是新建和修改反馈共用的校验
func (m Message) check() error {
	if strings.TrimSpace(m.Body) == "" {
		return errors.New("message body is required")
	}
	if err := CheckDate(m.WantBy); err != nil {
		return err
	}
	if m.Urgency != "" && !slices.Contains(Urgencies, m.Urgency) {
		return fmt.Errorf("unknown urgency %q", m.Urgency)
	}
	return nil
}

// ErrNotified 表示已经有会话确认收到这条反馈，提反馈的人那边不能再改、删。
var ErrNotified = errors.New("message already sent to a session")

// 还没有会话确认收到
const msgUnsent = ` AND delivered_at = 0`

// UpdateMessage 改留言的对象、内容、期限、紧急程度和图片：m.Images 是改完后还在的图。已清理的记录留着，只有 m.Images 里又出现同一张图时，putImages 才把它恢复成在用。
// unsentOnly 为真时只改还没有会话收到的，判断和修改在同一条语句里，不会跟会话确认抢。
func (s *Store) UpdateMessage(m Message, unsentOnly bool) error {
	if err := m.check(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := `UPDATE messages SET task_id = NULLIF(?, 0), project = ?, body = ?, want_by = ?, urgency = ? WHERE id = ?`
	if unsentOnly {
		q += msgUnsent
	}
	res, err := tx.Exec(q, m.TaskID, m.Project, strings.TrimSpace(m.Body), m.WantBy, m.Urgency, m.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		tx.Rollback()
		return s.msgChanged(res, m.ID)
	}
	if _, err := tx.Exec(`DELETE FROM message_images WHERE message_id = ? AND cleared_at = 0`, m.ID); err != nil {
		return err
	}
	if err := putImages(tx, m.ID, m.Images); err != nil {
		return err
	}
	return tx.Commit()
}

// ClearDoneImages 把任务在 before 之前完成的反馈图片记成已清理，返回记了几张。
// 任务完成早于反馈提出的不算：那是挂到做完的事上报的新问题，跟 msgView 判断办没办完一样。
func (s *Store) ClearDoneImages(before int64) (int, error) {
	res, err := s.db.Exec(`UPDATE message_images SET cleared_at = ? WHERE cleared_at = 0 AND message_id IN (
SELECT m.id FROM messages m JOIN tasks t ON t.id = m.task_id WHERE t.status = ? AND t.done_at >= m.created_at AND t.done_at < ?)`,
		s.now(), string(Done), before)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// ImageFiles 返回还有反馈在用的图片文件名
func (s *Store) ImageFiles() ([]string, error) {
	return column[string](s, `SELECT DISTINCT file FROM message_images WHERE cleared_at = 0 ORDER BY file`)
}

func (s *Store) DeleteMessage(id int64, unsentOnly bool) error {
	q := `DELETE FROM messages WHERE id = ?`
	if unsentOnly {
		q += msgUnsent
	}
	res, err := s.db.Exec(q, id)
	if err != nil {
		return err
	}
	return s.msgChanged(res, id)
}

// msgChanged 在一行都没改到时分清是留言不存在，还是已经有会话收到了。
func (s *Store) msgChanged(res sql.Result, id int64) error {
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	if _, err := s.Message(id); err != nil {
		return err
	}
	return ErrNotified
}
