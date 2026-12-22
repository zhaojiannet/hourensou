package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"

	"github.com/zhaojiannet/hourensou/internal/config"
)

// moneyRe 认带货币符号或货币单位的数字。整理提示词 writingRules 不许写金额，
// 但结果本身是金额时模型会照对话原文抄（「机票加住宿一共 123,456 円」），写库前用它再查一遍。
// 「块」也是量词（「2 块板子」），不算货币单位。
var moneyRe = regexp.MustCompile(`(?i)(?:[¥￥$＄€£]|\b(?:JPY|USD|CNY|RMB|EUR)\b)\s*[0-9０-９]|[0-9０-９][0-9０-９,，.．]*\s*(?:[万千百亿億]+\s*)?(?:円|元|日元|美元|美金|欧元|ドル|ユーロ|块钱|\b(?:JPY|USD|CNY|RMB|EUR)\b)`)

func hasMoney(s string) bool { return moneyRe.MatchString(s) }

const rewriteMoneySystem = `下面 JSON 数组里每一项是工作进度看板上的一句话，里面带了价格或金额，看板上不能出现。把每一句改写成不含任何价格、金额和货币数字的说法，保留做了什么、结果是什么，长度不超过原句。
例：「旅行预算做好了，机票加住宿一共 123,456 円」改成「旅行预算做好了，机票和住宿都算进去了」。
按原来的顺序返回同样多的句子。`

const rewriteMoneySchema = `{"type":"object","properties":{"texts":{"type":"array","items":{"type":"string"}}},"required":["texts"]}`

// scrubMoney 把整理结果里带金额的文字发回模型改写一次。改写失败或改完还带金额的就清空：
// log、wait_note 这些清空了只是少一句话；新建任务的标题清空后 AddTask 会拒绝，这条任务就不建。
func (s *summarizer) scrubMoney(ctx context.Context, cfg config.Config, label string, ops []op) {
	var fields []*string
	for i := range ops {
		o := &ops[i]
		for _, f := range []*string{&o.Title, &o.Log, &o.WaitNote, &o.Todo, &o.CancelReason, &o.Source} {
			if hasMoney(*f) {
				fields = append(fields, f)
			}
		}
		for j := range o.Checks {
			if hasMoney(o.Checks[j].Note) {
				fields = append(fields, &o.Checks[j].Note)
			}
		}
	}
	if len(fields) == 0 {
		return
	}
	texts := make([]string, len(fields))
	for i, f := range fields {
		texts[i] = *f
	}
	b, _ := json.Marshal(texts)
	var res struct {
		Texts []string `json:"texts"`
	}
	err := askModel(ctx, s.run, cfg.SummarizeModel(), rewriteMoneySystem, string(b), rewriteMoneySchema, &res)
	if err == nil && len(res.Texts) != len(fields) {
		err = fmt.Errorf("got %d texts, want %d", len(res.Texts), len(fields))
	}
	if err != nil {
		log.Printf("%s: rewrite money: %v", label, err)
	}
	for i, f := range fields {
		if err == nil && !hasMoney(res.Texts[i]) {
			*f = res.Texts[i]
			continue
		}
		log.Printf("%s: dropped text with money", label)
		*f = ""
	}
}
