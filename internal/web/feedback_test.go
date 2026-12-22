package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/zhaojiannet/hourensou/internal/store"
)

func TestMessageKeepsTaskThatBecameHidden(t *testing.T) {
	f := setup(t)
	id := f.ids["late"]
	m, err := f.st.AddMessage(store.Message{TaskID: id, Project: "/w/acme-site", Body: strings.Repeat("改一下。", 10)})
	if err != nil {
		t.Fatal(err)
	}
	f.st.UpdateTask(id, "", store.Patch{Private: ptr(true)})
	path := "/zh/message/" + itoa(m) + "/edit"
	_, body := f.do(t, "GET", path, nil, "pw")
	if !strings.Contains(body, `value="`+itoa(id)+`" selected`) || strings.Contains(body, "笔记导出 CSV 超时") {
		t.Fatal("挂着的任务要留在选项里，又不能露出标题")
	}
	r := f.post(t, path, url.Values{"about": {itoa(id)}, "body": {strings.Repeat("再改一下。", 10)}}, f.srv.URL)
	if got, _ := f.st.Message(m); r.StatusCode != 303 || got.TaskID != id {
		t.Fatalf("保存后应还挂着: %d %+v", r.StatusCode, got)
	}
	secret := itoa(f.ids["secret"])
	form := url.Values{"about": {secret}, "body": {strings.Repeat("再改一下。", 10)}}
	req, _ := http.NewRequest("POST", f.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", f.srv.URL)
	req.SetBasicAuth("anyone", "pw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	again, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusUnprocessableEntity || strings.Contains(string(again), `value="`+secret+`"`) {
		t.Fatalf("不能换挂到别的不公开任务上，也不能列出它: %d", resp.StatusCode)
	}
}
