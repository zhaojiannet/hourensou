package web

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/zhaojiannet/hourensou/internal/store"
)

var (
	inputTag  = regexp.MustCompile(`<input[^>]*>`)
	attrName  = regexp.MustCompile(` name="([^"]*)"`)
	attrValue = regexp.MustCompile(` value="([^"]*)"`)
	selected  = regexp.MustCompile(`(?s)<select[^>]*name="([^"]*)".*?</select>`)
	optionSel = regexp.MustCompile(`<option value="([^"]*)" selected`)
)

func pageForm(t *testing.T, body string) url.Values {
	t.Helper()
	out := url.Values{}
	for _, tag := range inputTag.FindAllString(body, -1) {
		n, v := attrName.FindStringSubmatch(tag), attrValue.FindStringSubmatch(tag)
		if n == nil || strings.Contains(tag, `type="checkbox"`) || strings.Contains(tag, `type="radio"`) && !strings.Contains(tag, " checked") {
			continue
		}
		value := ""
		if v != nil {
			value = html.UnescapeString(v[1])
		}
		out.Add(n[1], value)
	}
	for _, m := range selected.FindAllStringSubmatch(body, -1) {
		if o := optionSel.FindStringSubmatch(m[0]); o != nil {
			out.Set(m[1], o[1])
		}
	}
	return out
}

func TestEditKeepsWhatBackgroundChanged(t *testing.T) {
	f := setup(t)
	f.local = true
	id := f.ids["late"]
	path := "/zh/task/" + itoa(id) + "/edit"
	_, body := f.do(t, "GET", path, nil, "pw")
	form := pageForm(t, body)
	if form.Get("was_status") != "doing" || form.Get("status") != "doing" {
		t.Fatalf("表单没带上打开时的值: %v", form)
	}
	f.st.UpdateTask(id, "s1", store.Patch{Status: ptr(store.Done), Title: ptr("后台改的标题"), By: store.ByAuto})
	form.Set("note", "补一句说明")
	if r := f.post(t, path, form, f.srv.URL); r.StatusCode != 303 {
		t.Fatalf("保存: %d", r.StatusCode)
	}
	if tk, _ := f.st.Task(id); tk.Status != store.Done || tk.Title != "后台改的标题" || tk.Progress != 100 {
		t.Fatalf("没动过的字段不该盖掉后台整理的结果: %+v", tk)
	}
	form.Set("title", "我改的标题")
	f.post(t, path, form, f.srv.URL)
	if tk, _ := f.st.Task(id); tk.Title != "我改的标题" {
		t.Fatalf("动过的字段要存: %+v", tk)
	}
}
