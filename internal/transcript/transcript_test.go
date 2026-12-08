package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = `{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","entrypoint":"cli","timestamp":"2026-12-02T01:00:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"笔记导出太慢了，查一下"}}
{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:00:01Z","isMeta":true,"message":{"role":"user","content":"<system-reminder>x</system-reminder>"}}
{"type":"assistant","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:01:00Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"..."},{"type":"text","text":"改成分批查询了"},{"type":"tool_use","name":"Edit","input":{"file_path":"/w/acme-notes/export.go"}},{"type":"tool_use","name":"Bash","input":{"command":"git commit -m 'fix: 分批导出'"}},{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}
{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:01:02Z","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}
{"type":"assistant","sessionId":"s1","isSidechain":true,"timestamp":"2026-12-02T01:01:03Z","message":{"role":"assistant","content":[{"type":"text","text":"子代理的话"}]}}
{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:02:00Z","origin":{"kind":"peer"},"isMeta":true,"message":{"role":"user","content":"acme-site 那边已经部署"}}
{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:02:30Z","isCompactSummary":true,"message":{"role":"user","content":"This session is being continued"}}
{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:03:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"<command-name>/clear</command-name>"}}
{"type":"user","sessionId":"s1","cwd":"/w/acme-notes","timestamp":"2026-12-02T01:04:00Z","origin":{"kind":"human"},"message":{"role":"user","content":"还在写`

func TestRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(path, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}
	c, off, err := Read(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if c.Session != "s1" || c.Cwd != "/w/acme-notes" || c.Headless {
		t.Fatalf("chunk = %+v", c)
	}
	var got []string
	for _, it := range c.Items {
		got = append(got, string(it.Kind)+":"+it.Text)
	}
	want := []string{"user:笔记导出太慢了，查一下", "claude:改成分批查询了", "edit:/w/acme-notes/export.go",
		"git:git commit -m 'fix: 分批导出'", "peer:acme-site 那边已经部署"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("items =\n%v\nwant\n%v", got, want)
	}
	// 最后一行还没写完，留到下次
	if want := int64(strings.LastIndex(sample, "\n") + 1); off != want {
		t.Fatalf("offset = %d, want %d", off, want)
	}
	if !c.Meaningful() {
		t.Fatal("有用户的话，应该要整理")
	}
	r := c.Render(10000)
	if !strings.Contains(r, "[12-02") || !strings.Contains(r, "用户] 笔记导出太慢了") {
		t.Fatalf("render = %s", r)
	}

	os.WriteFile(path, []byte(sample+"了\"}}\n"), 0o600)
	c, _, err = Read(path, off)
	if err != nil || len(c.Items) != 1 || c.Items[0].Text != "还在写了" {
		t.Fatalf("续读 = %+v, %v", c.Items, err)
	}
}

func TestReadHeadless(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s2.jsonl")
	os.WriteFile(path, []byte(`{"type":"user","sessionId":"s2","cwd":"/w","entrypoint":"sdk-cli","timestamp":"2026-12-02T01:00:00Z","message":{"content":"hi"}}`+"\n"), 0o600)
	c, _, err := Read(path, 0)
	if err != nil || !c.Headless {
		t.Fatalf("claude -p 跑的会话应标成 Headless: %+v %v", c, err)
	}
	if ft, err := FirstTime(path); err != nil || ft.IsZero() {
		t.Fatalf("FirstTime = %v %v", ft, err)
	}
}

func TestRenderLimit(t *testing.T) {
	var c Chunk
	for range 50 {
		c.Items = append(c.Items, Item{Kind: Claude, Text: strings.Repeat("长", 5000)})
	}
	if n := len([]rune(c.Render(3000))); n > 3100 {
		t.Fatalf("render 长度 %d 超过上限", n)
	}
}

func TestMeaningfulClaudeOnly(t *testing.T) {
	if (Chunk{}).Meaningful() {
		t.Error("什么都没有的段不用整理")
	}
	c := Chunk{Items: []Item{{Kind: Claude, Text: "已经改好，正式站显示对了"}}}
	if !c.Meaningful() {
		t.Error("只有 Claude 汇报结果的段也要整理")
	}
}

func TestIsGitWrite(t *testing.T) {
	for cmd, want := range map[string]bool{
		"git commit -m x":                       true,
		"git -C site-a commit -q --amend":       true,
		`git -C "/w/my site" push origin main`:  true,
		"git -c user.name=x --no-pager commit":  true,
		"for r in a b; do git -C $r push; done": true,
		`git -c user.name="A B" commit -m x`:    true,
		"git -C site-a log --oneline":           false,
		"git merge-base main HEAD":              false,
		"git log --grep commit":                 false,
	} {
		if got := isGitWrite(cmd); got != want {
			t.Errorf("isGitWrite(%q) = %v", cmd, got)
		}
	}
}

func TestReadGitEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s3.jsonl")
	os.WriteFile(path, []byte(`{"type":"assistant","sessionId":"s3","cwd":"/w","timestamp":"2026-12-02T01:00:00Z","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git commit -m a"}},{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"git push"}}]}}
{"type":"user","sessionId":"s3","cwd":"/w","timestamp":"2026-12-02T01:00:09Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
`), 0o600)
	c, off, err := Read(path, 0)
	if err != nil || len(c.Runs) != 2 {
		t.Fatalf("runs = %+v, %v", c.Runs, err)
	}
	if got := c.Runs[0].End.Sub(c.Runs[0].At).Seconds(); got != 9 || !c.Runs[1].End.IsZero() {
		t.Fatalf("有结果的记结束时间，没结果的留空: %+v", c.Runs)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	f.WriteString(`{"type":"user","sessionId":"s3","cwd":"/w","timestamp":"2026-12-02T01:01:00Z","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"ok"}]}}` + "\n")
	next, _, err := Read(path, off, c.Running()...)
	if err != nil || len(next.Runs) != 1 || next.Runs[0].End.Sub(next.Runs[0].At).Seconds() != 60 || len(next.Running()) != 0 {
		t.Fatalf("上一段没跑完的命令，结果在这一段里: %+v, %v", next.Runs, err)
	}
}
