package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestEditCanStopWaitingOnTask(t *testing.T) {
	f := setup(t)
	f.local = true
	id := f.ids["blocked"]
	path := "/zh/task/" + itoa(id) + "/edit"
	_, body := f.do(t, "GET", path, nil, "pw")
	if !strings.Contains(body, "不再等「#"+itoa(f.ids["member"])) {
		t.Fatal("编辑页应显示在等哪条任务")
	}
	form := pageForm(t, body)
	f.post(t, path, form, f.srv.URL)
	if tk, _ := f.st.Task(id); tk.WaitTask == 0 {
		t.Fatal("没勾就不该解除")
	}
	form.Set("unwait", "on")
	bad := url.Values{}
	for k, v := range form {
		bad[k] = v
	}
	bad.Set("status", "scheduled")
	bad.Set("start", "")
	req, _ := http.NewRequest("POST", f.srv.URL+path, strings.NewReader(bad.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", f.srv.URL)
	req.SetBasicAuth("anyone", "pw")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if again, _ := io.ReadAll(resp.Body); !strings.Contains(string(again), `name="unwait" checked`) {
		t.Fatal("保存出错重新显示时，勾选要留着")
	}
	f.post(t, path, form, f.srv.URL)
	if tk, _ := f.st.Task(id); tk.WaitTask != 0 {
		t.Fatalf("勾了应解除受阻: %+v", tk)
	}
}
