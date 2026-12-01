package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
)

//go:embed i18n/*.json
var i18nFS embed.FS

var langCodes = config.Langs

// Lang 是一种界面语言。任务名、进展、留言是记录下来的原文，不经过这里。
type Lang struct {
	Code          string
	HTML          string            `json:"html"`
	Name          string            `json:"name"`
	Weekdays      []string          `json:"weekdays"`
	WeekdaysShort []string          `json:"weekdays_short"`
	Months        []string          `json:"months"`
	MonthsShort   []string          `json:"months_short"`
	Strings       map[string]string `json:"strings"`
}

func loadLangs() (map[string]*Lang, error) {
	out := map[string]*Lang{}
	for _, code := range langCodes {
		b, err := i18nFS.ReadFile("i18n/" + code + ".json")
		if err != nil {
			return nil, err
		}
		l := &Lang{Code: code}
		if err := json.Unmarshal(b, l); err != nil {
			return nil, fmt.Errorf("i18n/%s.json: %w", code, err)
		}
		out[code] = l
	}
	return out, nil
}

// Base 是这种语言页面的路径前缀。
func (l *Lang) Base() string { return "/" + l.Code }

// Font 返回正文字体的 class。日文页要用日文字体，否则汉字会显示成中文字形。
func (l *Lang) Font() string {
	if l.Code == "ja" {
		return "font-ja"
	}
	return "font-sans"
}

// T 取一条界面文字，kv 是成对的占位符名和值。n 为 1 时优先用 key_one（英文单复数）。
func (l *Lang) T(key string, kv ...any) string {
	s, ok := l.Strings[key]
	if len(kv) >= 2 && kv[0] == "n" && fmt.Sprint(kv[1]) == "1" {
		if one, has := l.Strings[key+"_one"]; has {
			s, ok = one, true
		}
	}
	if !ok {
		return "{" + key + "}"
	}
	return fill(s, kv...)
}

// Around 把含 {x} 的文字拆成前后两段，模板在中间放链接。
func (l *Lang) Around(key string) []string {
	before, after, _ := strings.Cut(l.Strings[key], "{x}")
	return []string{before, after}
}

func fill(s string, kv ...any) string {
	for i := 0; i+1 < len(kv); i += 2 {
		s = strings.ReplaceAll(s, "{"+fmt.Sprint(kv[i])+"}", fmt.Sprint(kv[i+1]))
	}
	return s
}

// MD 是页面上统一的短日期格式，各语言一样。
func MD(t time.Time) string { return t.Format("01-02") }

// MDHM 是页面上统一的月日时分格式。
func MDHM(t time.Time) string { return t.Format("01-02 15:04") }

// MDString 把 YYYY-MM-DD 转成 MM-DD，格式不对时原样返回。
func MDString(d string) string {
	if t, err := time.ParseInLocation(time.DateOnly, d, time.Local); err == nil {
		return MD(t)
	}
	return d
}

func (l *Lang) Today(t time.Time) string {
	return l.T("fmt_today", "m", int(t.Month()), "d", t.Day(), "wd", l.Weekdays[t.Weekday()], "month", l.Months[t.Month()-1])
}

func (l *Lang) DateWeekday(d string) string {
	t, err := time.ParseInLocation(time.DateOnly, d, time.Local)
	if err != nil {
		return d
	}
	return l.T("fmt_md_wd", "md", MD(t), "wds", l.WeekdaysShort[t.Weekday()])
}

func (l *Lang) WeekRange(monday time.Time) string {
	sunday := monday.AddDate(0, 0, 6)
	_, n := monday.ISOWeek()
	return l.T("fmt_week", "n", n,
		"m1", int(monday.Month()), "d1", monday.Day(), "mon1", l.MonthsShort[monday.Month()-1],
		"m2", int(sunday.Month()), "d2", sunday.Day(), "mon2", l.MonthsShort[sunday.Month()-1])
}

func (l *Lang) Urgency(u string) string {
	return l.T("urg_" + u)
}

// pickLang 在提供的语言 on 里按 cookie、再按 Accept-Language 选，都对不上时用 def。
func pickLang(cookie, accept string, on []string, def string) string {
	for _, c := range on {
		if cookie == c {
			return c
		}
	}
	type cand struct {
		code string
		q    float64
	}
	best := cand{def, -1}
	for _, part := range strings.Split(accept, ",") {
		tag, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				q = f
			}
		}
		code := strings.ToLower(tag)
		if len(code) > 2 {
			code = code[:2]
		}
		for _, c := range on {
			if code == c && q > best.q {
				best = cand{c, q}
			}
		}
	}
	return best.code
}
