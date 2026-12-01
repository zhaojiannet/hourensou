package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestHasMoney(t *testing.T) {
	for s, want := range map[string]bool{
		"机票加住宿一共 123,456 円":         true,
		"单价 ¥2,800":                  true,
		"报价 $120":                    true,
		"一共 1.5 万円":                  true,
		"预算 300元":                    true,
		"price 500 JPY":              true,
		"USD 30":                     true,
		"3 天行程，2 晚住宿":            false,
		"换了 2 块板子":                   false,
		"数量超过 99 条显示「99 条以上」":       false,
		"$HOME 下的配置":                 false,
	} {
		if got := hasMoney(s); got != want {
			t.Errorf("hasMoney(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestSummarizeRewritesMoney(t *testing.T) {
	e := testEnv(t)
	root := gitRepo(t)
	var rewrites int
	s, _ := testSummarizer(t, e, func(prompt string) (string, error) {
		if strings.HasPrefix(prompt, "[") {
			rewrites++
			if !strings.Contains(prompt, "123,456 円") || !strings.Contains(prompt, "¥5,000") {
				t.Errorf("改写请求缺句子: %s", prompt)
			}
			// 第二句改完还带金额，要被清掉
			return `{"texts":["机票和住宿都算进去了","¥5,000 的报价单"]}`, nil
		}
		return `{"ops":[{"action":"add","title":"旅行预算表","status":"done","progress":100,"log":"机票加住宿一共 123,456 円"},` +
			`{"action":"add","title":"¥5,000 的报价单","status":"done","log":"做完了"}]}`, nil
	})
	writeTranscript(t, s, "s1", root, e.st.Now().Add(-10*time.Minute), "做个旅行预算表", "claude:做好了")
	s.tick(context.Background())

	if rewrites != 1 {
		t.Fatalf("带金额的句子应一次发去改写，实际 %d 次", rewrites)
	}
	tasks, _ := e.st.Tasks(root)
	if len(tasks) != 1 || tasks[0].Title != "旅行预算表" {
		t.Fatalf("标题改完还带金额的任务不应建，tasks = %+v", tasks)
	}
	logs, _ := e.st.Logs(tasks[0].ID)
	if len(logs) == 0 || logs[len(logs)-1].Text != "机票和住宿都算进去了" {
		t.Fatalf("进展应换成改写后的句子，logs = %+v", logs)
	}
}

func TestScrubMoneyDropsOnFailure(t *testing.T) {
	e := testEnv(t)
	s, _ := testSummarizer(t, e, func(string) (string, error) { return `{"texts":[]}`, nil })
	ops := []op{{Action: "update", ID: 1, Log: "机票加住宿一共 123,456 円", WaitNote: "等同伴确认"}}
	s.scrubMoney(context.Background(), e.cfg, "test", ops)
	if ops[0].Log != "" || ops[0].WaitNote != "等同伴确认" {
		t.Fatalf("改写返回条数不对时带金额的句子应清空、其他不动，op = %+v", ops[0])
	}
}
