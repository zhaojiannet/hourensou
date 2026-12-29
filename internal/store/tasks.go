package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type Status string

const (
	Planned   Status = "planned"
	Scheduled Status = "scheduled"
	Doing     Status = "doing"
	Done      Status = "done"
	Cancelled Status = "cancelled"
)

// DoneDays 是进度页「已完成」显示多少天内完成的任务。后台翻译、回查已完成任务的推送也只管这些天
const DoneDays = 30

// DoneSince 返回「已完成」显示范围的起点：从 now 当天 0 点往前推 DoneDays 天。
func DoneSince(now time.Time) int64 {
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -DoneDays).Unix()
}

// Statuses 是全部状态，按先后排
var Statuses = []Status{Planned, Scheduled, Doing, Done, Cancelled}

// StatusNames 是 Statuses 的写法，报错、命令行帮助、给模型的输出格式都从这里列
func StatusNames() []string {
	out := make([]string, len(Statuses))
	for i, st := range Statuses {
		out[i] = string(st)
	}
	return out
}

func ParseStatus(s string) (Status, error) {
	if st := Status(s); slices.Contains(Statuses, st) {
		return st, nil
	}
	return "", fmt.Errorf("unknown status %q, want %s", s, strings.Join(StatusNames(), "|"))
}

// Push、Deploy、Failed 只由程序按推送和构建结果设（advance.go），跟 AutoDone 一起出现。
type Stage string

const (
	Dev    Stage = ""
	Verify Stage = "verify"
	Commit Stage = "commit"
	Push   Stage = "push"
	Deploy Stage = "deploy"
	Failed Stage = "failed"
)

// Stages 是人和自动整理能设的阶段的写法，Dev 写作 dev
var Stages = []string{"dev", string(Verify), string(Commit)}

func ParseStage(s string) (Stage, error) {
	switch {
	case s == "dev":
		return Dev, nil
	case slices.Contains(Stages, s):
		return Stage(s), nil
	}
	return "", fmt.Errorf("unknown stage %q, want %s", s, strings.Join(Stages, "|"))
}

func (t Task) Leftover() bool {
	return (t.Status == Planned || t.Status == Scheduled) && t.Stage == Verify
}

func (g Stage) program() bool { return g == Push || g == Deploy || g == Failed }

type Task struct {
	ID       int64
	Project  string
	Title    string
	Status   Status
	Stage    Stage
	Progress int
	// WaitTask、WaitNote 是受阻标记：进行中的任务在等别的任务、别人或外部，自己推进不了
	WaitTask     int64
	WaitNote     string
	Todo         string
	Source       string
	Private      bool
	CancelReason string
	PlanStart    string
	Due          string
	DueFirst     string
	DueChanges   int
	StartedAt    int64
	DoneAt       int64
	LastSession  string
	CreatedAt    int64
	UpdatedAt    int64
	// AutoDone：代码已提交，在等推送、部署，上线后由页面服务自动改成完成
	AutoDone bool
	// UpdatedBy 是最后一次改它的是谁：ByAuto（后台整理）、ByManual（命令行），空表示更早的版本没记
	UpdatedBy string
	// Follows 是这条接着做的那条任务：那条完成后另起的下一步，或别的会话里接着它再做的工作
	Follows int64
}

const (
	ByAuto   = "auto"
	ByManual = "manual"
)

// Patch 里为 nil 的字段不改。WaitTask、Follows 为 0 表示清掉。
type Patch struct {
	Title     *string
	Status    *Status
	Stage     *Stage
	Progress  *int
	Due       *string
	PlanStart *string
	WaitTask  *int64
	Follows   *int64
	WaitNote  *string
	Todo      *string
	Source    *string
	Private   *bool
	Reason    *string
	Commits   []string
	// CommitRoots 按提交号记提交所在的仓库，没记的按任务所在项目算。会话可能把任务记在一个项目、提交在另一个仓库
	CommitRoots map[string]string
	Log         string
	// On 是这次变化实际发生的日期（YYYY-MM-DD），补录前几天的事时用；空表示现在
	On string
	// At 是这次变化发生的确切时间（Unix 秒），程序按构建时间自动完成时用，优先于 On
	At int64
	// AutoDone 只由程序设；为 nil 且改了状态时清掉，人工改过状态就不再自动处理
	AutoDone *bool
	// By 记到 Task.UpdatedBy，空表示不改。命令行改了后台整理的结果时记一条纠正，后台整理时拿来参考
	By string
	// Redone：已完成的任务又接着改了，状态不变，完成时间挪到这次。「已完成」列表和工作量重评按它算；
	// 周报按 task_logs 里的状态记录归周（internal/web/week.go 的 classifyWeek），不跟着挪
	Redone bool
}

type Log struct {
	TaskID int64
	At     int64
	Status Status
	Due    string
	Text   string
}

const taskCols = `id, project, title, status, stage, progress, COALESCE(wait_task, 0), wait_note, source,
private, cancel_reason, plan_start, due, due_first, due_changes, started_at, done_at, last_session, created_at, updated_at, auto_done, updated_by,
COALESCE(follows, 0), todo`

type scanner interface{ Scan(dest ...any) error }

func scanTask(r scanner) (Task, error) {
	var t Task
	err := r.Scan(&t.ID, &t.Project, &t.Title, &t.Status, &t.Stage, &t.Progress, &t.WaitTask, &t.WaitNote, &t.Source,
		&t.Private, &t.CancelReason, &t.PlanStart, &t.Due, &t.DueFirst, &t.DueChanges, &t.StartedAt, &t.DoneAt,
		&t.LastSession, &t.CreatedAt, &t.UpdatedAt, &t.AutoDone, &t.UpdatedBy, &t.Follows, &t.Todo)
	return t, err
}

func (s *Store) AddTask(project, session string, p Patch) (int64, error) {
	if p.Title == nil || trim(p.Title) == "" {
		return 0, errors.New("title is required")
	}
	if p.Status == nil {
		st := Planned
		p.Status = &st
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := s.now()
	at, err := s.patchTime(p)
	if err != nil {
		return 0, err
	}
	// status 先写空，交给 apply 当作一次状态变化处理，这样建任务时也会留下第一条状态记录，简报靠它推算每周的状态
	res, err := tx.Exec(`INSERT INTO tasks (project, title, status, created_at, updated_at) VALUES (?, ?, '', ?, ?)`,
		project, trim(p.Title), at, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	t := Task{ID: id, Project: project, CreatedAt: at}
	if err := apply(tx, &t, p, session, at, now); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (s *Store) UpdateTask(id int64, session string, p Patch) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	t, err := scanTask(tx.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task #%d: %w", id, ErrNotFound)
	}
	if err != nil {
		return err
	}
	at, err := s.patchTime(p)
	if err != nil {
		return err
	}
	if err := apply(tx, &t, p, session, at, s.now()); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) patchTime(p Patch) (int64, error) {
	if p.At > 0 {
		return p.At, nil
	}
	return s.eventTime(p.On)
}

// eventTime 把 --on 的日期换成时间戳：取那天、现在的钟点；今天或不给就是现在。
func (s *Store) eventTime(on string) (int64, error) {
	now := s.Now()
	if on == "" {
		return now.Unix(), nil
	}
	d, err := time.ParseInLocation(time.DateOnly, on, now.Location())
	if err != nil {
		return 0, fmt.Errorf("invalid --on date %q, want YYYY-MM-DD", on)
	}
	at := time.Date(d.Year(), d.Month(), d.Day(), now.Hour(), now.Minute(), now.Second(), 0, now.Location())
	if at.After(now) {
		return 0, fmt.Errorf("--on %s is in the future", on)
	}
	return at.Unix(), nil
}

// apply 里状态变化、进展记录用 at（事情发生的时间），updated_at 用 now（这条记录被改的时间），
// 页面顶部的「更新于」看的是后者。
func apply(tx *sql.Tx, t *Task, p Patch, session string, at, now int64) error {
	before, prevBy := t.describe(), t.UpdatedBy
	if p.Title != nil {
		if trim(p.Title) == "" {
			return errors.New("title must not be empty")
		}
		t.Title = trim(p.Title)
	}
	if p.Progress != nil {
		if *p.Progress < 0 || *p.Progress > 100 {
			return errors.New("progress must be between 0 and 100")
		}
		t.Progress = *p.Progress
	}
	if p.PlanStart != nil {
		if err := CheckDate(*p.PlanStart); err != nil {
			return err
		}
		t.PlanStart = *p.PlanStart
	}
	logDue := ""
	if p.Due != nil && *p.Due != t.Due {
		if err := CheckDate(*p.Due); err != nil {
			return err
		}
		if t.Due != "" && *p.Due != "" {
			t.DueChanges++
			logDue = *p.Due
		}
		if t.DueFirst == "" {
			t.DueFirst = *p.Due
		}
		t.Due = *p.Due
	}
	if p.WaitTask != nil {
		if *p.WaitTask != 0 {
			if *p.WaitTask == t.ID {
				return errors.New("a task cannot wait on itself")
			}
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM tasks WHERE id = ?`, *p.WaitTask).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("task #%d: %w", *p.WaitTask, ErrNotFound)
			}
		}
		t.WaitTask = *p.WaitTask
	}
	if p.Follows != nil {
		if *p.Follows != 0 {
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM tasks WHERE id = ?`, *p.Follows).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("task #%d: %w", *p.Follows, ErrNotFound)
			}
		}
		t.Follows = *p.Follows
	}
	if p.WaitNote != nil {
		t.WaitNote = trim(p.WaitNote)
	}
	if p.Todo != nil {
		t.Todo = trim(p.Todo)
	}
	if p.Stage != nil {
		t.Stage = *p.Stage
	}
	if p.Source != nil {
		t.Source = JoinSources(SplitSources(*p.Source))
	}
	if p.Private != nil {
		t.Private = *p.Private
	}
	if p.Reason != nil {
		t.CancelReason = trim(p.Reason)
	}

	was := t.Status
	var logStatus Status
	if p.Status != nil && *p.Status != t.Status {
		ns := *p.Status
		if t.Status == Done {
			t.DoneAt = 0
		}
		switch ns {
		case Scheduled:
			if t.PlanStart != "" && p.PlanStart == nil && p.Stage != nil && *p.Stage == Verify && t.PlanStart <= time.Unix(now, 0).Format("2006-01-02") {
				return errors.New("status scheduled with --stage verify needs a new --start YYYY-MM-DD")
			}
		case Doing:
			if t.StartedAt == 0 {
				t.StartedAt = at
			}
		case Done:
			// 一段对话里就做完的任务不经过 doing，开始时间按完成时算
			if t.StartedAt == 0 {
				t.StartedAt = at
			}
			// 构建常在 Claude 答完之前就好了，完成不能记得比上一次改状态还早
			var last int64
			if err := tx.QueryRow(`SELECT COALESCE(MAX(at), 0) FROM task_logs WHERE task_id = ? AND status != ''`, t.ID).Scan(&last); err != nil {
				return err
			}
			at = max(at, last)
			t.DoneAt, t.Progress = at, 100
		case Cancelled:
			if t.CancelReason == "" {
				return errors.New("status cancelled needs --reason TEXT")
			}
		}
		if ns != Doing {
			t.WaitTask, t.WaitNote, t.Todo = 0, "", ""
			leftover := (ns == Planned || ns == Scheduled) && t.Stage == Verify && t.StartedAt != 0 && (p.Stage != nil || was != Doing)
			if !leftover {
				t.Stage = Dev
			}
		}
		t.Status = ns
		logStatus = ns
	} else if p.Redone && t.Status == Done && at > t.DoneAt {
		// at 是这段对话最后一条记录的时间，可能早于 advance 按构建完成写的完成时间
		t.DoneAt = at
	}
	if t.Status != Doing && (t.WaitTask != 0 || t.WaitNote != "") {
		return errors.New("--wait-task / --wait only apply to status doing")
	}
	if t.Status != Doing && t.Todo != "" {
		return errors.New("--todo only applies to status doing")
	}
	if t.Status == Scheduled && t.PlanStart == "" {
		return errors.New("status scheduled needs --start YYYY-MM-DD")
	}
	if t.Status != Doing && t.Stage != Dev && !(t.Leftover() && t.StartedAt != 0) {
		return errors.New("--stage only applies to status doing")
	}

	if p.AutoDone != nil {
		t.AutoDone = *p.AutoDone
	} else if p.Status != nil {
		t.AutoDone = false
	}
	if p.Stage != nil && !p.Stage.program() && p.AutoDone == nil {
		t.AutoDone = false
	}
	if was == Done && t.Status == Doing && !t.AutoDone && t.Progress == 100 && p.Progress == nil {
		t.Progress = 90
	}
	// 程序设的阶段跟着 AutoDone 走：人改过状态、不再自动处理时，留着「待推送」之类就没人会改了
	if !t.AutoDone && t.Stage.program() {
		t.Stage = Dev
	}
	t.UpdatedAt = now
	if p.By != "" {
		t.UpdatedBy = p.By
	}
	if session != "" {
		t.LastSession = session
	}
	_, err := tx.Exec(`UPDATE tasks SET title = ?, status = ?, stage = ?, progress = ?, wait_task = NULLIF(?, 0), wait_note = ?,
source = ?, private = ?, cancel_reason = ?, plan_start = ?, due = ?, due_first = ?, due_changes = ?,
started_at = ?, done_at = ?, last_session = ?, updated_at = ?, auto_done = ?, updated_by = ?, follows = NULLIF(?, 0), todo = ? WHERE id = ?`,
		t.Title, t.Status, t.Stage, t.Progress, t.WaitTask, t.WaitNote, t.Source, t.Private, t.CancelReason,
		t.PlanStart, t.Due, t.DueFirst, t.DueChanges, t.StartedAt, t.DoneAt, t.LastSession, t.UpdatedAt, t.AutoDone, t.UpdatedBy, t.Follows, t.Todo, t.ID)
	if err != nil {
		return err
	}
	if after := t.describe(); p.By == ByManual && prevBy == ByAuto && after != before {
		if _, err := tx.Exec(`INSERT INTO corrections (at, task_id, before, after, note) VALUES (?, ?, ?, ?, ?)`,
			now, t.ID, before, after, strings.TrimSpace(p.Log)); err != nil {
			return err
		}
	}
	text := strings.TrimSpace(p.Log)
	if logStatus != "" || logDue != "" || text != "" {
		if _, err := tx.Exec(`INSERT INTO task_logs (task_id, at, status, due, text) VALUES (?, ?, ?, ?, ?)`,
			t.ID, at, logStatus, logDue, text); err != nil {
			return err
		}
	}
	for _, c := range p.Commits {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		root := p.CommitRoots[c]
		if root == "" {
			root = t.Project
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO task_commits (task_id, sha, root) VALUES (?, ?, ?)`, t.ID, c, root); err != nil {
			return err
		}
	}
	if session != "" {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO task_sessions (task_id, session) VALUES (?, ?)`, t.ID, session); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) Task(id int64) (Task, error) {
	t, err := scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("task #%d: %w", id, ErrNotFound)
	}
	return t, err
}

// Tasks 按 id 顺序返回任务。project 为空时返回所有项目的。
func (s *Store) Tasks(project string) ([]Task, error) {
	q := `SELECT ` + taskCols + ` FROM tasks`
	var args []any
	if project != "" {
		q += ` WHERE project = ?`
		args = append(args, project)
	}
	return s.tasks(q+` ORDER BY id`, args...)
}

func (s *Store) tasks(q string, args ...any) ([]Task, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Task
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Logs 返回一条任务的记录，新的在前。
func (s *Store) Logs(taskID int64) ([]Log, error) {
	return s.logs(`SELECT task_id, at, status, due, text FROM task_logs WHERE task_id = ? ORDER BY at DESC, id DESC`, taskID)
}

// StatusLogs 返回所有状态变化记录，按时间先后，简报用它推算某一时刻每条任务处在什么状态。
func (s *Store) StatusLogs() ([]Log, error) {
	return s.logs(`SELECT task_id, at, status, due, text FROM task_logs WHERE status != '' ORDER BY at, id`)
}

func (s *Store) LogsSince(at int64) ([]Log, error) {
	return s.logs(`SELECT task_id, at, status, due, text FROM task_logs WHERE at >= ? ORDER BY at, id`, at)
}

func (s *Store) logs(q string, args ...any) ([]Log, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Log
	for rows.Next() {
		var l Log
		if err := rows.Scan(&l.TaskID, &l.At, &l.Status, &l.Due, &l.Text); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// AutoTasks 返回在等推送、部署、上线后要自动完成的任务。
func (s *Store) AutoTasks() ([]Task, error) {
	return s.tasks(`SELECT ` + taskCols + ` FROM tasks WHERE auto_done = 1 AND status = 'doing' ORDER BY id`)
}

// SessionTasks 是这个会话登记、更新过，还没完成、也不在等上线自动完成的任务。
func (s *Store) SessionTasks(session string) ([]Task, error) {
	return s.tasks(`SELECT `+taskCols+` FROM tasks WHERE id IN (SELECT task_id FROM task_sessions WHERE session = ?)
AND status NOT IN ('done', 'cancelled') AND auto_done = 0 ORDER BY id`, session)
}

// CommitRef 是任务挂的一个提交和它所在的仓库。
type CommitRef struct {
	SHA  string
	Root string
}

// CommitList 是这次要挂的提交，没记仓库的按 project 算。
func (p Patch) CommitList(project string) []CommitRef {
	out := make([]CommitRef, 0, len(p.Commits))
	for _, c := range p.Commits {
		if c = strings.TrimSpace(c); c == "" {
			continue
		}
		root := p.CommitRoots[c]
		if root == "" {
			root = project
		}
		out = append(out, CommitRef{SHA: c, Root: root})
	}
	return out
}

// CommitRoots 返回各任务挂的提交所在的仓库，没记仓库的就在任务所在项目里，不列。
func (s *Store) CommitRoots() (map[int64][]string, error) {
	rows, err := s.db.Query(`SELECT DISTINCT task_id, root FROM task_commits WHERE root != '' ORDER BY task_id, root`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64][]string{}
	for rows.Next() {
		var id int64
		var root string
		if err := rows.Scan(&id, &root); err != nil {
			return nil, err
		}
		out[id] = append(out[id], root)
	}
	return out, rows.Err()
}

// ReplaceCommit 把任务挂的提交 old 换成 next，仓库不变，改动行数重新算。next 已经挂着时（提交号长短可能不同）只去掉 old。
func (s *Store) ReplaceCommit(taskID int64, old, next string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR IGNORE INTO task_commits (task_id, sha, root) SELECT task_id, :next, root FROM task_commits c WHERE task_id = :id AND sha = :old
AND NOT EXISTS (SELECT 1 FROM task_commits o WHERE o.task_id = c.task_id AND o.sha != c.sha AND (o.sha LIKE :next || '%' OR :next LIKE o.sha || '%'))`,
		sql.Named("next", next), sql.Named("id", taskID), sql.Named("old", old)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM task_commits WHERE task_id = ? AND sha = ?`, taskID, old); err != nil {
		return err
	}
	return tx.Commit()
}

// CommitRefs 返回任务挂的提交和各自所在的仓库，没记仓库的按任务所在项目算。
func (s *Store) CommitRefs(taskID int64) ([]CommitRef, error) {
	rows, err := s.db.Query(`SELECT c.sha, COALESCE(NULLIF(c.root, ''), t.project) FROM task_commits c JOIN tasks t ON t.id = c.task_id
WHERE c.task_id = ? ORDER BY c.rowid`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CommitRef
	for rows.Next() {
		var c CommitRef
		if err := rows.Scan(&c.SHA, &c.Root); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) Commits(taskID int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT sha FROM task_commits WHERE task_id = ? ORDER BY rowid`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// 进度不算，差一点不算纠正
func (t Task) describe() string {
	s := "「" + t.Title + "」" + string(t.Status)
	if t.Stage != Dev {
		s += "·" + string(t.Stage)
	}
	if t.WaitNote != "" {
		s += "（受阻：" + t.WaitNote + "）"
	}
	if t.WaitTask != 0 {
		s += fmt.Sprintf("（受阻：等 #%d）", t.WaitTask)
	}
	if t.Todo != "" {
		s += "（待办：" + t.Todo + "）"
	}
	return s
}

type Correction struct {
	ID      int64
	At      int64
	Project string
	Private bool // 任务现在是不是不公开
	Before  string
	After   string
	Note    string
}

// Corrections 返回最近 n 条用户改过后台整理结果的记录，新的在前；n 为负数时返回全部。
func (s *Store) Corrections(n int) ([]Correction, error) {
	rows, err := s.db.Query(`SELECT c.id, c.at, t.project, t.private, c.before, c.after, c.note FROM corrections c
JOIN tasks t ON t.id = c.task_id ORDER BY c.at DESC, c.id DESC LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Correction
	for rows.Next() {
		var c Correction
		if err := rows.Scan(&c.ID, &c.At, &c.Project, &c.Private, &c.Before, &c.After, &c.Note); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) DeleteCorrection(id int64) error {
	_, err := s.db.Exec(`DELETE FROM corrections WHERE id = ?`, id)
	return err
}

// Label 是用过的一个来源，N 是用它的任务数
type Label struct {
	Name string
	N    int
}

// SourceSep 隔开一条任务的几个来源。来源存在 tasks.source 一列里，几个人用它连起来
const SourceSep = "、"

// SplitSources 把来源拆成一个个名字，去掉空的和重复的。逗号也当分隔，手打时容易打成逗号
func SplitSources(s string) []string {
	var out []string
	for _, n := range strings.FieldsFunc(s, func(r rune) bool { return r == '、' || r == ',' || r == '，' }) {
		if n = strings.TrimSpace(n); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// JoinSources 是 SplitSources 的反过程
func JoinSources(names []string) string {
	return strings.Join(names, SourceSep)
}

// MapSources 把来源里每个人换成 f 的结果，f 返回空的去掉，换完重复的合成一个。
func MapSources(s string, f func(string) string) string {
	names := SplitSources(s)
	for i, n := range names {
		names[i] = f(n)
	}
	return JoinSources(SplitSources(JoinSources(names)))
}

// Labels 列出所有任务用过的来源，一个人算一个，按用的任务多少排。
func (s *Store) Labels() ([]Label, error) {
	rows, err := s.db.Query(`SELECT source FROM tasks WHERE source != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	n := map[string]int{}
	for rows.Next() {
		var src string
		if err := rows.Scan(&src); err != nil {
			return nil, err
		}
		for _, name := range SplitSources(src) {
			n[name]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]Label, 0, len(n))
	for name, c := range n {
		out = append(out, Label{Name: name, N: c})
	}
	slices.SortFunc(out, func(a, b Label) int { return cmp.Or(cmp.Compare(b.N, a.N), cmp.Compare(a.Name, b.Name)) })
	return out, nil
}

// RenameSource 把所有任务来源里叫 old 的那个人改成 name；任务里本来就有 name 的，合成一个。
func (s *Store) RenameSource(old, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("source name is required")
	}
	return s.replaceSource(old, name)
}

// ClearSource 把所有任务来源里叫 name 的那个人去掉，别的人留着。
func (s *Store) ClearSource(name string) error {
	return s.replaceSource(name, "")
}

// replaceSource 把来源里的 old 换成 name，name 为空就去掉。名字连在一列里，SQL 比不出整名，只能逐条拆开换
func (s *Store) replaceSource(old, name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query(`SELECT id, source FROM tasks WHERE instr(source, ?) > 0`, old)
	if err != nil {
		return err
	}
	changed := map[int64]string{}
	for rows.Next() {
		var id int64
		var src string
		if err := rows.Scan(&id, &src); err != nil {
			rows.Close()
			return err
		}
		if !slices.Contains(SplitSources(src), old) {
			continue
		}
		changed[id] = MapSources(src, func(n string) string {
			if n == old {
				return name
			}
			return n
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for id, src := range changed {
		if _, err := tx.Exec(`UPDATE tasks SET source = ? WHERE id = ?`, src, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// taskChildTables 是按 task_id 挂在任务上的表，删任务、删项目时一起删
var taskChildTables = []string{"task_logs", "task_commits", "task_sessions", "corrections", "task_checks", "task_loads"}

// DeleteTask 删掉任务和它的记录、提交、会话、纠正。在等它的任务改成不等任何任务，接着它做的任务去掉这层关联，
// 针对它的留言改成不挂任务，留言本身留着。
func (s *Store) DeleteTask(id int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE tasks SET wait_task = NULL WHERE wait_task = ?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE tasks SET follows = NULL WHERE follows = ?`, id); err != nil {
		return err
	}
	// 留言不挂任务后按项目送，项目取这条任务的
	if _, err := tx.Exec(`UPDATE messages SET project = (SELECT project FROM tasks WHERE id = ?), task_id = NULL WHERE task_id = ?`, id, id); err != nil {
		return err
	}
	for _, t := range taskChildTables {
		if _, err := tx.Exec(`DELETE FROM `+t+` WHERE task_id = ?`, id); err != nil {
			return err
		}
	}
	res, err := tx.Exec(`DELETE FROM tasks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("task #%d: %w", id, ErrNotFound)
	}
	return tx.Commit()
}

// MergeTask 把任务 from 并进同一项目的任务 into，再删掉 from。
// from 的进展挪到 into 的轨迹里，只留文字：状态、期限的标记是 from 自己的，留着会在 into 里显示一个不属于它的「已完成」。
func (s *Store) MergeTask(from, into int64) error {
	if from == into {
		return errors.New("cannot merge a task into itself")
	}
	src, err := s.Task(from)
	if err != nil {
		return err
	}
	dst, err := s.Task(into)
	if err != nil {
		return err
	}
	if src.Project != dst.Project {
		return errors.New("tasks are in different projects")
	}
	start := dst.StartedAt
	if src.StartedAt != 0 && (start == 0 || src.StartedAt < start) {
		start = src.StartedAt
	}
	done := dst.DoneAt
	if src.Status == Done && dst.Status == Done {
		done = max(done, src.DoneAt)
	}
	// 往上找 into 接着的那一串：里面有接着 from 的就断开，不然改挂 into 后会绕成一圈
	follows, cut, inChain := dst.Follows, int64(0), false
	for cur := dst; cur.Follows != 0; {
		if cur.Follows == from {
			cut = cur.ID
			break
		}
		if cur, err = s.Task(cur.Follows); err != nil {
			return err
		}
	}
	for cur := src; cur.Follows != 0 && !inChain; {
		if inChain = cur.Follows == into; inChain {
			break
		}
		if cur, err = s.Task(cur.Follows); err != nil {
			return err
		}
	}
	if (follows == 0 || follows == from) && !inChain {
		follows = src.Follows
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`UPDATE task_logs SET task_id = :into, status = '', due = '' WHERE task_id = :from`,
		`DELETE FROM task_logs WHERE task_id = :into AND status = '' AND due = '' AND text = ''`,
		`INSERT OR IGNORE INTO task_commits (task_id, sha, lines, root) SELECT :into, sha, lines, root FROM task_commits WHERE task_id = :from`,
		`INSERT OR IGNORE INTO task_sessions (task_id, session) SELECT :into, session FROM task_sessions WHERE task_id = :from`,
		// 同一种检查两边都有时留新的那次
		`INSERT INTO task_checks (task_id, kind, result, at, note) SELECT :into, kind, result, at, note FROM task_checks WHERE task_id = :from
		 ON CONFLICT (task_id, kind) DO UPDATE SET result = excluded.result, at = excluded.at, note = excluded.note WHERE excluded.at > task_checks.at`,
		`DELETE FROM task_commits WHERE task_id = :from`,
		`DELETE FROM task_sessions WHERE task_id = :from`,
		`DELETE FROM task_checks WHERE task_id = :from`,
		// 合并后工作量变了，两边的级别都作废，重新定
		`DELETE FROM task_loads WHERE task_id IN (:from, :into)`,
		`UPDATE corrections SET task_id = :into WHERE task_id = :from`,
		`UPDATE messages SET task_id = :into WHERE task_id = :from`,
		`UPDATE tasks SET wait_task = CASE id WHEN :into THEN NULL ELSE :into END WHERE wait_task = :from`,
		`UPDATE tasks SET follows = CASE id WHEN :cut THEN NULL ELSE :into END WHERE follows = :from`,
		`UPDATE tasks SET started_at = :start, done_at = :done, follows = NULLIF(:follows, 0), private = :private, updated_at = :now WHERE id = :into`,
		`DELETE FROM tasks WHERE id = :from`,
	} {
		if _, err := tx.Exec(q, sql.Named("from", from), sql.Named("into", into), sql.Named("start", start), sql.Named("done", done),
			sql.Named("follows", follows), sql.Named("cut", cut), sql.Named("private", src.Private || dst.Private), sql.Named("now", s.now())); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteProject 删掉一个项目在库里的全部记录：任务和挂在任务上的一切、留言、会话、提交推送构建的记录。
// transcripts 只存读到对话文件哪里，不删：删了以后这个项目重新显示时，会把以前的对话从头再整理一遍。
func (s *Store) DeleteProject(root string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	const ids = `(SELECT id FROM tasks WHERE project = ?)`
	qs := []string{`UPDATE tasks SET wait_task = NULL WHERE wait_task IN ` + ids, `UPDATE tasks SET follows = NULL WHERE follows IN ` + ids}
	for _, t := range taskChildTables {
		qs = append(qs, `DELETE FROM `+t+` WHERE task_id IN `+ids)
	}
	for _, q := range append(qs,
		// 挂在任务上的留言 project 可能是空的，两种都要删
		`DELETE FROM messages WHERE task_id IN `+ids+` OR project = ?`,
		`DELETE FROM records WHERE session IN (SELECT id FROM sessions WHERE project = ?)`,
		`DELETE FROM sessions WHERE project = ?`,
		`DELETE FROM claude_procs WHERE project = ?`,
		`DELETE FROM pushes WHERE project = ?`,
		`DELETE FROM builds WHERE project = ?`,
		`DELETE FROM tasks WHERE project = ?`,
	) {
		args := []any{root}
		if strings.Count(q, "?") == 2 {
			args = append(args, root)
		}
		if _, err := tx.Exec(q, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}
