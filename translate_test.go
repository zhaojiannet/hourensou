package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// testTranslator 的模型替身把每条原文译成「原文|语言」，并记下每次收到的原文
func testTranslator(t *testing.T, e *env) (*translator, *[][]string) {
	t.Helper()
	var calls [][]string
	return &translator{e: e, run: func(_ context.Context, _, _, prompt, schema string) ([]byte, error) {
		var v map[string]any
		if err := json.Unmarshal([]byte(schema), &v); err != nil {
			t.Fatalf("schema 不是 JSON: %v", err)
		}
		_, list, _ := strings.Cut(prompt, "\n\n")
		var in []struct {
			ID   int    `json:"id"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(list), &in); err != nil {
			t.Fatalf("prompt: %v", err)
		}
		var texts []string
		var items []map[string]any
		for _, x := range in {
			texts = append(texts, x.Text)
			items = append(items, map[string]any{"id": x.ID, "zh": x.Text + "|zh", "ja": x.Text + "|ja", "en": x.Text + "|en"})
		}
		calls = append(calls, texts)
		return json.Marshal(map[string]any{"items": items})
	}}, &calls
}

func ptrB(b bool) *bool { return &b }

func TestTranslate(t *testing.T) {
	e := testEnv(t)
	add := func(project string, p store.Patch) int64 {
		id, err := e.st.AddTask(project, "s1", p)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	doing := store.Doing
	pub := add("/p", store.Patch{Title: ptrS("标签系统"), Status: &doing, Log: "接口写完了", Source: ptrS("佐藤さん、山田さん")})
	add("/p", store.Patch{Title: ptrS("不公开的事"), Status: &doing, Private: ptrB(true)})
	hid := add("/hidden", store.Patch{Title: ptrS("隐藏项目的事")})
	done := store.Done
	old := e.st.Now
	e.st.Now = func() time.Time { return old().AddDate(0, 0, -40) }
	add("/p", store.Patch{Title: ptrS("很早完成的事"), Status: &done})
	e.st.Now = old
	if _, err := e.st.AddMessage(store.Message{TaskID: pub, Body: "什么时候上线？"}); err != nil {
		t.Fatal(err)
	}

	for _, m := range []store.Message{{TaskID: hid, Body: "隐藏任务的反馈"}, {Project: "/hidden", Body: "隐藏项目的新需求"}} {
		if _, err := e.st.AddMessage(m); err != nil {
			t.Fatal(err)
		}
	}

	tr, calls := testTranslator(t, e)
	tr.tick(context.Background())
	if len(*calls) != 0 {
		t.Fatal("没开翻译时不应调模型")
	}

	cfg := config.Config{Port: config.DefaultPort, Exclude: []string{"/hidden"}, Translate: true}
	if err := cfg.Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	if n, _ := tr.Untranslated(); n != 3 {
		t.Errorf("待翻译条数 = %d, want 3", n)
	}
	if err := tr.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 {
		t.Fatalf("调了 %d 次模型", len(*calls))
	}
	got := strings.Join((*calls)[0], "/")
	for _, want := range []string{"标签系统", "接口写完了", "什么时候上线？"} {
		if !strings.Contains(got, want) {
			t.Errorf("应翻译 %q: %s", want, got)
		}
	}
	for _, skip := range []string{"不公开的事", "隐藏项目的事", "隐藏任务的反馈", "隐藏项目的新需求", "很早完成的事", "山田さん"} {
		if strings.Contains(got, skip) {
			t.Errorf("不应翻译 %q", skip)
		}
	}
	ja, _ := e.st.Translations("ja")
	if ja[store.TextKey("标签系统")] != "标签系统|ja" {
		t.Errorf("日语译文: %v", ja)
	}
	if n, _ := tr.Untranslated(); n != 0 {
		t.Errorf("翻完后还有 %d 条", n)
	}

	tr.tick(context.Background())
	if len(*calls) != 1 {
		t.Error("都翻好了不应再调模型")
	}
	if err := e.st.UpdateTask(pub, "s1", store.Patch{Title: ptrS("标签系统改版")}); err != nil {
		t.Fatal(err)
	}
	tr.tick(context.Background())
	if len(*calls) != 2 || strings.Join((*calls)[1], "/") != "标签系统改版" {
		t.Errorf("改了标题应只翻新标题: %v", *calls)
	}

	// 只提供一种语言时没东西可翻
	cfg.UILangs = []string{"ja"}
	cfg.Save(e.dataDir)
	e.st.UpdateTask(pub, "s1", store.Patch{Title: ptrS("又改了")})
	tr.tick(context.Background())
	if len(*calls) != 2 {
		t.Error("只有一种语言时不应翻译")
	}
}

func TestTranslateBatches(t *testing.T) {
	e := testEnv(t)
	doing := store.Doing
	for i := range translateBatch + 5 {
		if _, err := e.st.AddTask("/p", "s1", store.Patch{Title: ptrS("任务 " + strings.Repeat("长", i%3) + string(rune('A'+i%26)) + string(rune('a'+i/26))), Status: &doing}); err != nil {
			t.Fatal(err)
		}
	}
	if err := (config.Config{Port: config.DefaultPort, Translate: true}).Save(e.dataDir); err != nil {
		t.Fatal(err)
	}
	tr, calls := testTranslator(t, e)
	tr.tick(context.Background())
	if len(*calls) != 2 || len((*calls)[0]) != translateBatch || len((*calls)[1]) != 5 {
		var n []int
		for _, c := range *calls {
			n = append(n, len(c))
		}
		t.Errorf("每批条数 = %v, want [%d 5]", n, translateBatch)
	}
}
