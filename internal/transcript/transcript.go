// Package transcript 读 Claude Code 的会话记录文件（~/.claude/projects/<目录>/<会话号>.jsonl），
// 抽出整理任务要用的内容：用户说的话、Claude 的回复、改了哪些文件、跑了哪些 git 命令。
package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
)

type Kind string

const (
	User   Kind = "user"
	Peer   Kind = "peer"
	Claude Kind = "claude"
	Edit   Kind = "edit"
	Git    Kind = "git"
)

// Stamp 是写进给模型的提示里的时间格式，整理和复查都用它
const Stamp = "01-02 15:04"

// Clip 把超过 n 个字的文本截到 n 个字，末尾加「…」。
func Clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

type Item struct {
	At   time.Time
	Kind Kind
	Text string
	Cwd  string
}

// Run 是一条写入 git 的命令的运行时间，还没读到结果时 End 为零值。
type Run struct {
	ID      string
	At, End time.Time
}

type Chunk struct {
	Session string
	Cwd     string
	// Headless 为真表示这是 claude -p 或 SDK 跑的会话，不是人在用
	Headless bool
	Items    []Item
	// Runs 包括这段里的 git 命令和传给 Read 的 runs
	Runs []Run
}

type line struct {
	Type        string    `json:"type"`
	SessionID   string    `json:"sessionId"`
	Cwd         string    `json:"cwd"`
	Entrypoint  string    `json:"entrypoint"`
	Timestamp   time.Time `json:"timestamp"`
	IsSidechain bool      `json:"isSidechain"`
	IsMeta      bool      `json:"isMeta"`
	IsCompact   bool      `json:"isCompactSummary"`
	Origin      struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	Attachment struct {
		Type        string          `json:"type"`
		Prompt      json.RawMessage `json:"prompt"`
		CommandMode string          `json:"commandMode"`
		Origin      struct {
			Kind string `json:"kind"`
		} `json:"origin"`
	} `json:"attachment"`
}

type block struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	ID        string `json:"id"`
	ToolUseID string `json:"tool_use_id"`
	Name      string `json:"name"`
	Input     struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Command      string `json:"command"`
	} `json:"input"`
}

// FirstTime 返回文件第一条带时间的记录的时间，判断这个会话是不是在开始自动整理之后才开的。
func FirstTime(path string) (time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var l line
		if json.Unmarshal(sc.Bytes(), &l) == nil && !l.Timestamp.IsZero() {
			return l.Timestamp, nil
		}
	}
	return time.Time{}, sc.Err()
}

// StartDir 返回会话启动时的目录：文件里第一条带 cwd 的记录。文件还没写出来（会话刚开始）时返回空字符串。
func StartDir(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var l line
		if json.Unmarshal(sc.Bytes(), &l) == nil && l.Cwd != "" {
			return l.Cwd, nil
		}
	}
	return "", sc.Err()
}

// Output 是一次模型回复的时间和输出 token 数。
type Output struct {
	At     time.Time
	Tokens int
}

// Outputs 读一个会话记录文件里每次模型回复的输出 token 数，子代理的记录（isSidechain 为真）也读。
// 同一次回复按内容块拆成几行写，每行的 usage 相同，按 message.id 只算一次。
func Outputs(path string) ([]Output, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Output
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		b := sc.Bytes()
		if !bytes.Contains(b, []byte(`"type":"assistant"`)) {
			continue
		}
		var l struct {
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				ID    string `json:"id"`
				Usage struct {
					OutputTokens int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(b, &l) != nil || l.Message.ID == "" || seen[l.Message.ID] {
			continue
		}
		seen[l.Message.ID] = true
		out = append(out, Output{At: l.Timestamp, Tokens: l.Message.Usage.OutputTokens})
	}
	return out, sc.Err()
}

// Read 从 offset 读到文件里最后一个完整的行，返回抽出的内容和读到的位置。
// 最后一行可能还在写，没有换行符的部分留到下次。runs 是上一段留下的 git 命令，这一段里读到结果的会记上结束时间。
func Read(path string, offset int64, runs ...Run) (Chunk, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return Chunk{}, offset, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return Chunk{}, offset, err
	}
	c := Chunk{Runs: slices.Clone(runs)}
	r := bufio.NewReaderSize(f, 1<<20)
	pos := offset
	for {
		b, err := r.ReadBytes('\n')
		if err == io.EOF {
			break
		}
		if err != nil {
			return c, pos, err
		}
		pos += int64(len(b))
		parse(&c, bytes.TrimSpace(b))
	}
	return c, pos, nil
}

func parse(c *Chunk, b []byte) {
	if len(b) == 0 || (!bytes.Contains(b, []byte(`"type":"user"`)) && !bytes.Contains(b, []byte(`"type":"assistant"`)) && !bytes.Contains(b, []byte(`"queued_command"`))) {
		return
	}
	var l line
	if json.Unmarshal(b, &l) != nil || l.IsSidechain {
		return
	}
	if l.SessionID != "" {
		c.Session = l.SessionID
	}
	if l.Cwd != "" {
		c.Cwd = l.Cwd
	}
	if strings.HasPrefix(l.Entrypoint, "sdk") {
		c.Headless = true
	}
	add := func(k Kind, text string) {
		if text = strings.TrimSpace(text); text != "" {
			c.Items = append(c.Items, Item{At: l.Timestamp, Kind: k, Text: text, Cwd: l.Cwd})
		}
	}
	addPrompt := func(origin string, raw json.RawMessage) {
		text := content(raw)
		switch origin {
		case "peer":
			add(Peer, text)
		case "human", "":
			// 斜杠命令、钩子、系统提醒这类由 Claude Code 插进来的内容都以标签开头
			if !strings.HasPrefix(text, "<") {
				add(User, text)
			}
		}
	}
	switch l.Type {
	case "attachment":
		// Claude 干活途中收到的消息只存成附件，没有 user 类型的行
		if a := l.Attachment; a.Type == "queued_command" && a.CommandMode == "prompt" {
			addPrompt(a.Origin.Kind, a.Prompt)
		}
	case "user":
		c.finish(l.Message.Content, l.Timestamp)
		if l.IsCompact || (l.IsMeta && l.Origin.Kind != "peer") {
			return
		}
		addPrompt(l.Origin.Kind, l.Message.Content)
	case "assistant":
		var blocks []block
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			return
		}
		for _, bl := range blocks {
			switch {
			case bl.Type == "text":
				add(Claude, bl.Text)
			case bl.Type != "tool_use":
			case bl.Input.FilePath != "" && (bl.Name == "Edit" || bl.Name == "Write" || bl.Name == "MultiEdit"):
				add(Edit, bl.Input.FilePath)
			case bl.Input.NotebookPath != "" && bl.Name == "NotebookEdit":
				add(Edit, bl.Input.NotebookPath)
			case bl.Name == "Bash" && isGitWrite(bl.Input.Command):
				add(Git, firstLines(bl.Input.Command, 3))
				if bl.ID != "" {
					c.Runs = append(c.Runs, Run{ID: bl.ID, At: l.Timestamp})
				}
			}
		}
	}
}

// 会话记录把工具结果写在 user 类型的行里，用这一行的时间当命令的结束时间
func (c *Chunk) finish(raw json.RawMessage, at time.Time) {
	var blocks []block
	if len(c.Running()) == 0 || json.Unmarshal(raw, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			continue
		}
		if i := slices.IndexFunc(c.Runs, func(r Run) bool { return r.ID == b.ToolUseID }); i >= 0 {
			c.Runs[i].End = at
		}
	}
}

// Running 是还没读到结果的 git 命令。
func (c Chunk) Running() []Run {
	return slices.DeleteFunc(slices.Clone(c.Runs), func(r Run) bool { return !r.End.IsZero() })
}

// content 取用户消息里的文字：可能是字符串，也可能是块数组（带图片时），工具结果不算。
func content(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// git 和子命令之间可以有 -C 目录、-c 配置和别的全局选项
var gitWrite = regexp.MustCompile(`\bgit(\s+-[Cc]\s+("[^"]*"|'[^']*'|[^\s"'])+|\s+--?[\w-]+(=("[^"]*"|'[^']*'|[^\s"'])+)?)*\s+(commit|push|merge|rebase|cherry-pick|revert)([^\w-]|$)`)

func isGitWrite(cmd string) bool { return gitWrite.MatchString(cmd) }

func firstLines(s string, n int) string {
	lines := strings.SplitN(s, "\n", n+1)
	if len(lines) > n {
		lines = append(lines[:n], "…")
	}
	return strings.Join(lines, "\n")
}

// Meaningful 为假表示这段里什么都没有，不用整理。
// 只有 Claude 回复的段也要整理：用户发话 15 秒后整理一次（cmd_hook.go 的 promptDelay），
// Claude 做得久时，做完的结果只在之后这段回复里，后台任务做完后的汇报也一样
func (c Chunk) Meaningful() bool { return len(c.Items) > 0 }

// Start 是这段内容里最早的时间。
func (c Chunk) Start() time.Time {
	if len(c.Items) == 0 {
		return time.Time{}
	}
	return c.Items[0].At
}

// Render 把内容排成给整理任务的模型看的文字，超过 limit 个字时先截短 Claude 的长回复，再去掉中间部分。
func (c Chunk) Render(limit int) string {
	for _, claudeMax := range []int{4000, 1200, 400} {
		if s := c.render(claudeMax); len([]rune(s)) <= limit {
			return s
		}
	}
	s := []rune(c.render(400))
	head := limit / 3
	return string(s[:head]) + "\n…（中间省略）…\n" + string(s[len(s)-(limit-head):])
}

func (c Chunk) render(claudeMax int) string {
	var b strings.Builder
	edits := map[string]bool{}
	for _, it := range c.Items {
		text := it.Text
		switch it.Kind {
		case Edit:
			if edits[text] {
				continue
			}
			edits[text] = true
		case Claude:
			text = Clip(text, claudeMax)
		case User, Peer:
			text = Clip(text, 3000)
		}
		b.WriteString("[" + it.At.Local().Format(Stamp) + " " + label[it.Kind] + "] " + text + "\n")
	}
	return b.String()
}

var label = map[Kind]string{User: "用户", Peer: "其他会话发来", Claude: "Claude", Edit: "改了文件", Git: "git 命令"}
