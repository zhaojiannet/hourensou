// Package transcript 读 Claude Code 的会话记录文件（~/.claude/projects/<目录>/<会话号>.jsonl），
// 抽出整理任务要用的内容：用户说的话、Claude 的回复、改了哪些文件、跑了哪些 git 命令。
package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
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
}

type Chunk struct {
	Session string
	Cwd     string
	// Headless 为真表示这是 claude -p 或 SDK 跑的会话，不是人在用
	Headless bool
	Items    []Item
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
}

type block struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	Input struct {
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

// Read 从 offset 读到文件里最后一个完整的行，返回抽出的内容和读到的位置。
// 最后一行可能还在写，没有换行符的部分留到下次。
func Read(path string, offset int64) (Chunk, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return Chunk{}, offset, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return Chunk{}, offset, err
	}
	var c Chunk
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
	if len(b) == 0 || (!bytes.Contains(b, []byte(`"type":"user"`)) && !bytes.Contains(b, []byte(`"type":"assistant"`))) {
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
			c.Items = append(c.Items, Item{At: l.Timestamp, Kind: k, Text: text})
		}
	}
	switch l.Type {
	case "user":
		if l.IsCompact || (l.IsMeta && l.Origin.Kind != "peer") {
			return
		}
		k := User
		switch l.Origin.Kind {
		case "peer":
			k = Peer
		case "human", "":
		default:
			return
		}
		text := content(l.Message.Content)
		// 斜杠命令、钩子、系统提醒这类由 Claude Code 插进来的内容都以标签开头
		if k == User && strings.HasPrefix(text, "<") {
			return
		}
		add(k, text)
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
			}
		}
	}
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

func isGitWrite(cmd string) bool {
	for _, w := range []string{"git commit", "git push", "git merge", "git rebase", "git cherry-pick", "git revert"} {
		if strings.Contains(cmd, w) {
			return true
		}
	}
	return false
}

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
