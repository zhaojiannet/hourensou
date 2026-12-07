package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

const (
	// 一批最多这么多条、这么多字，单条超长的自己一批
	translateBatch     = 40
	translateBatchRune = 6000
	// 每分钟最多翻几批，别跟自动整理抢太多额度
	translateBatchesPerTick = 3
)

type translator struct {
	e   *env
	run runModel
}

func (t *translator) loop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := t.tick(ctx); err != nil {
			log.Printf("translate: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// pending 是一段还缺译文的原文。
type pending struct {
	text string
	at   int64
}

func (t *translator) tick(ctx context.Context) error {
	cfg, err := config.Load(t.e.dataDir)
	if err != nil {
		return err
	}
	langs := cfg.Enabled()
	if !cfg.Translate || len(langs) < 2 {
		return nil
	}
	todo, err := t.todo(cfg, langs)
	if err != nil {
		return err
	}
	for range translateBatchesPerTick {
		if len(todo) == 0 || ctx.Err() != nil {
			return nil
		}
		n, runes := 0, 0
		for n < len(todo) && n < translateBatch {
			r := len([]rune(todo[n].text))
			if n > 0 && runes+r > translateBatchRune {
				break
			}
			n, runes = n+1, runes+r
		}
		if err := t.batch(ctx, cfg, langs, todo[:n]); err != nil {
			return err
		}
		log.Printf("translate: %d texts into %s", n, strings.Join(langs, ", "))
		todo = todo[n:]
	}
	return nil
}

// Untranslated 返回还缺译文的条数，设置页显示。
func (t *translator) Untranslated() (int, error) {
	cfg, err := config.Load(t.e.dataDir)
	if err != nil {
		return 0, err
	}
	todo, err := t.todo(cfg, cfg.Enabled())
	return len(todo), err
}

// todo 返回至少缺一种语言译文的原文，新的在前。
func (t *translator) todo(cfg config.Config, langs []string) ([]pending, error) {
	have := map[string]map[string]string{}
	for _, lang := range langs {
		m, err := t.e.st.Translations(lang)
		if err != nil {
			return nil, err
		}
		have[lang] = m
	}
	texts, err := t.sources(cfg)
	if err != nil {
		return nil, err
	}
	var todo []pending
	for _, p := range texts {
		k := store.TextKey(p.text)
		for _, lang := range langs {
			if _, ok := have[lang][k]; !ok {
				todo = append(todo, p)
				break
			}
		}
	}
	return todo, nil
}

// sources 列出页面上别人能看到、要翻译的文字，新的在前，同样的文字只留一份：
// 公开任务的标题、受阻说明和进展，最近的反馈和回复。不公开的任务、隐藏的项目（连同它的反馈）、已取消的不翻。
// 来源多是人名带さん这类称呼，模型会把它译成「先生」，所以不翻，页面上一律显示原文。
func (t *translator) sources(cfg config.Config) ([]pending, error) {
	tasks, err := t.e.st.Tasks("")
	if err != nil {
		return nil, err
	}
	// 已完成的只翻进度页上还显示的；更早的在往周简报里显示原文
	since := store.DoneSince(t.e.st.Now())
	var out []pending
	add := func(text string, at int64) {
		if text = strings.TrimSpace(text); text != "" {
			out = append(out, pending{text: text, at: at})
		}
	}
	project := map[int64]string{}
	for _, task := range tasks {
		project[task.ID] = task.Project
		if task.Private || cfg.Excluded(task.Project) || task.Status == store.Cancelled || task.Status == store.Done && task.DoneAt < since {
			continue
		}
		add(task.Title, task.UpdatedAt)
		add(task.WaitNote, task.UpdatedAt)
		logs, err := t.e.st.Logs(task.ID)
		if err != nil {
			return nil, err
		}
		for _, lg := range logs {
			add(lg.Text, lg.At)
		}
	}
	msgs, err := t.e.st.Messages(50)
	if err != nil {
		return nil, err
	}
	for _, m := range msgs {
		if cfg.Excluded(m.Project) || cfg.Excluded(project[m.TaskID]) {
			continue
		}
		add(m.Body, m.CreatedAt)
		add(m.Reply, m.RepliedAt)
	}
	slices.SortStableFunc(out, func(a, b pending) int { return cmp.Compare(b.at, a.at) })
	seen := map[string]bool{}
	return slices.DeleteFunc(out, func(p pending) bool {
		if seen[p.text] {
			return true
		}
		seen[p.text] = true
		return false
	}), nil
}

const translateSystem = `你把一个工作进度页面上的文字翻译成指定的几种语言：zh 是简体中文，ja 是日语，en 是英语。每条文字都给出全部目标语言的译文。
- 只翻译，不增删内容，不加解释。
- 项目名、任务号（#12 这类）、代码里的名字、命令、文件名、网址、产品名、公司名、人名照原样保留。
- 原文主要是用某种目标语言写的，那种语言逐字照原样返回，连空格、标点都不改；夹在里面的别的语言的词（比如中文里的日文词）也不翻、不改写。
- 保持原文简短的说法，标题不要译成长句。`

func (t *translator) batch(ctx context.Context, cfg config.Config, langs []string, items []pending) error {
	type in struct {
		ID   int    `json:"id"`
		Text string `json:"text"`
	}
	list := make([]in, len(items))
	for i, p := range items {
		list[i] = in{ID: i, Text: p.text}
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	prompt := fmt.Sprintf("目标语言：%s\n\n%s", strings.Join(langs, ", "), b)
	var res struct {
		Items []map[string]any `json:"items"`
	}
	if err := askModel(ctx, t.run, cfg.TranslateWith(), translateSystem, prompt, translateSchema(langs), &res); err != nil {
		return fmt.Errorf("translate: %w", err)
	}
	got := map[string]map[string]string{}
	for _, it := range res.Items {
		id, ok := it["id"].(float64)
		if !ok || id < 0 || int(id) >= len(items) {
			continue
		}
		k := store.TextKey(items[int(id)].text)
		for _, lang := range langs {
			if s, ok := it[lang].(string); ok && strings.TrimSpace(s) != "" {
				if got[lang] == nil {
					got[lang] = map[string]string{}
				}
				got[lang][k] = s
			}
		}
	}
	for _, lang := range langs {
		if err := t.e.st.SaveTranslations(lang, got[lang]); err != nil {
			return err
		}
	}
	return nil
}

// translateSchema 要求每条都给出全部目标语言。
func translateSchema(langs []string) string {
	props := map[string]any{"id": map[string]string{"type": "integer"}}
	for _, lang := range langs {
		props[lang] = map[string]string{"type": "string"}
	}
	item := map[string]any{"type": "object", "properties": props, "required": append([]string{"id"}, langs...), "additionalProperties": false}
	b, _ := json.Marshal(map[string]any{"type": "object", "required": []string{"items"}, "additionalProperties": false,
		"properties": map[string]any{"items": map[string]any{"type": "array", "items": item}}})
	return string(b)
}
