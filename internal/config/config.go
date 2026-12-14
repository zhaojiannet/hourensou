// Package config 读写数据目录里的 config.json：端口、隐藏的项目、项目显示名、是否关闭页面密码、后台自动整理、界面语言和内容翻译的设置。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

const DefaultPort = 7878

// 后台自动整理的默认值和可选值
const (
	DefaultModel       = "sonnet"
	DefaultIdleMinutes = 2
	DefaultReviewHour  = 8
)

var Models = []string{"sonnet", "haiku", "opus"}

// DefaultTranslateModel 是内容翻译的默认模型：翻译只是改写文字，用不着整理那样判断
const DefaultTranslateModel = "haiku"

// Langs 是界面提供的全部语言，顺序就是语言菜单里的顺序
var Langs = []string{"zh", "ja", "en"}

// DefaultLang 是浏览器语言一个都对不上、又没在设置里选默认语言时用的语言
const DefaultLang = "en"

type Config struct {
	Port    int      `json:"port"`
	Exclude []string `json:"exclude,omitempty"`
	// Deleted 是在设置页彻底删除过的项目：设置页不再列出，也永远不再记录
	Deleted []string          `json:"deleted,omitempty"`
	Names   map[string]string `json:"names,omitempty"`
	// SourceRenames 是在设置页给来源改过的名字：旧名 → 新名，新名为空表示删掉了。
	// 后台整理按对话原话记，记成旧名的换成新名，删掉的不记
	SourceRenames map[string]string `json:"source_renames,omitempty"`
	// Visitors 是在设置页给访客 IP 起的名字
	Visitors map[string]string `json:"visitors,omitempty"`
	// Claude Code 的 userConfig 存了密码后命令行清不掉，关闭密码只能靠这个开关
	NoPassword bool `json:"no_password,omitempty"`

	// 后台自动整理：暂停后会话记录照常累积，恢复时从暂停处接着整理
	SummarizeOff bool   `json:"summarize_off,omitempty"`
	Model        string `json:"model,omitempty"`
	// 会话停了这么多分钟没有新内容才整理
	IdleMinutes int `json:"idle_minutes,omitempty"`
	// 每天几点后复查没完成的任务；指针区分没设（用默认）和设成 0 点
	ReviewHour *int `json:"review_hour,omitempty"`

	// UILangs 是提供的界面语言，空表示全部提供；存的是勾选的，以后加了新语言默认不提供
	UILangs []string `json:"langs,omitempty"`
	// MainLang 是浏览器语言都对不上时用的语言
	MainLang string `json:"default_lang,omitempty"`
	// 内容翻译默认关：要花本机 Claude 的额度，只用一种语言的人用不着
	Translate      bool   `json:"translate,omitempty"`
	TranslateModel string `json:"translate_model,omitempty"`

	// 反馈附图默认开；关掉后表单不收新图，已有的图照常显示、照常清理
	NoImages bool `json:"no_images,omitempty"`
}

func path(dir string) string { return filepath.Join(dir, "config.json") }

func Load(dir string) (Config, error) {
	c := Config{Port: DefaultPort}
	b, err := os.ReadFile(path(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path(dir), err)
	}
	if c.Port == 0 {
		c.Port = DefaultPort
	}
	return c, nil
}

func (c Config) SummarizeModel() string {
	if slices.Contains(Models, c.Model) {
		return c.Model
	}
	return DefaultModel
}

// TranslateWith 返回内容翻译用的模型。
func (c Config) TranslateWith() string {
	if slices.Contains(Models, c.TranslateModel) {
		return c.TranslateModel
	}
	return DefaultTranslateModel
}

// Enabled 返回提供的界面语言，按 Langs 的顺序。设置里没勾或勾的都不认识时全部提供。
func (c Config) Enabled() []string {
	var out []string
	for _, code := range Langs {
		if slices.Contains(c.UILangs, code) {
			out = append(out, code)
		}
	}
	if len(out) == 0 {
		return Langs
	}
	return out
}

// Default 返回浏览器语言都对不上时用的语言，一定在 Enabled 里。
func (c Config) Default() string {
	on := c.Enabled()
	for _, code := range []string{c.MainLang, DefaultLang} {
		if slices.Contains(on, code) {
			return code
		}
	}
	return on[0]
}

func (c Config) Idle() int {
	if c.IdleMinutes >= 1 && c.IdleMinutes <= 60 {
		return c.IdleMinutes
	}
	return DefaultIdleMinutes
}

func (c Config) Review() int {
	if c.ReviewHour != nil && *c.ReviewHour >= 0 && *c.ReviewHour <= 23 {
		return *c.ReviewHour
	}
	return DefaultReviewHour
}

func (c Config) Save(dir string) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path(dir) + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path(dir))
}

// Renamed 返回来源改过的名字，删掉了的返回空，没改过就原样返回。
func (c Config) Renamed(name string) string {
	if n, ok := c.SourceRenames[name]; ok {
		return n
	}
	return name
}

// Rename 记下 old 改成了 name。以前改成 old 的也指向 name，改回原名的去掉，免得出现 A→A。
// name 以前删掉过的，重新启用。
func (c *Config) Rename(old, name string) {
	if c.SourceRenames == nil {
		c.SourceRenames = map[string]string{}
	}
	m := c.SourceRenames
	if n, ok := m[name]; ok && n == "" {
		delete(m, name)
	}
	for k, v := range m {
		if v == old {
			m[k] = name
		}
	}
	m[old] = name
	for k, v := range m {
		if k == v {
			delete(m, k)
		}
	}
}

// Drop 记下删掉了 name，以前改成 name 的也一起删掉。
func (c *Config) Drop(name string) {
	c.Rename(name, "")
}

// Excluded 判断这个项目记不记录，隐藏的、删除过的都不记
func (c Config) Excluded(root string) bool {
	return slices.Contains(c.Exclude, root) || slices.Contains(c.Deleted, root)
}

// Name 返回项目显示名，没配置就用根目录的目录名。
func (c Config) Name(root string) string {
	if n := c.Names[root]; n != "" {
		return n
	}
	return filepath.Base(root)
}
