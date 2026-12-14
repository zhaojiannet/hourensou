package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/store"
)

type part struct {
	name string
	data []byte
}

// pngOf 生成一张 2×2 的 PNG，c 不同内容就不同
func pngOf(t *testing.T, c uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{c, 0, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// upload 按浏览器的样子用 multipart 提交带图片的表单，不跟随跳转
func (f *fixture) upload(t *testing.T, path string, form url.Values, files ...part) (*http.Response, string) {
	t.Helper()
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	for k, vs := range form {
		for _, v := range vs {
			mw.WriteField(k, v)
		}
	}
	for _, p := range files {
		w, _ := mw.CreateFormFile("images", p.name)
		w.Write(p.data)
	}
	mw.Close()
	req, _ := http.NewRequest("POST", f.srv.URL+path, &b)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Origin", f.srv.URL)
	req.SetBasicAuth("anyone", "pw")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func names(imgs []store.Image) []string {
	var out []string
	for _, img := range imgs {
		out = append(out, img.File)
	}
	return out
}

// age 把图片文件的修改时间往前拨，越过 sweepGrace
func (f *fixture) age(t *testing.T, name string) {
	t.Helper()
	old := time.Now().Add(-2 * sweepGrace)
	if err := os.Chtimes(filepath.Join(paths.Uploads(f.dir), name), old, old); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) exists(name string) bool {
	_, err := os.Stat(filepath.Join(paths.Uploads(f.dir), name))
	return err == nil
}

func TestMessageImagesRejectNonImagesAndTooMany(t *testing.T) {
	f := setup(t)
	form := url.Values{"about": {"new"}, "body": {strings.Repeat("字", 30)}}
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	resp, body := f.upload(t, "/zh/message", form, part{"x.png", svg})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "「x.png」不是 PNG") {
		t.Fatalf("SVG 改了扩展名也要按内容拒收: %d", resp.StatusCode)
	}
	var five []part
	for i := range 5 {
		five = append(five, part{"a.png", pngOf(t, uint8(i))})
	}
	if resp, body := f.upload(t, "/zh/message", form, five...); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "图片最多 4 张") {
		t.Fatalf("超过张数: %d", resp.StatusCode)
	}
	if p, _ := f.st.Pending(); len(p) != 0 {
		t.Fatalf("有错时不存反馈: %+v", p)
	}
	if entries, _ := os.ReadDir(paths.Uploads(f.dir)); len(entries) != 0 {
		t.Fatalf("有错时不写文件: %d 个", len(entries))
	}
}

func TestMessageImagesUploadServeEditDelete(t *testing.T) {
	f := setup(t)
	form := url.Values{"about": {"new"}, "body": {strings.Repeat("字", 30)}}
	a, b := pngOf(t, 1), pngOf(t, 2)
	if resp, _ := f.upload(t, "/zh/message", form, part{"a.png", a}, part{"again.png", a}, part{"b.png", b}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d", resp.StatusCode)
	}
	p, _ := f.st.Pending()
	if len(p) != 1 || len(p[0].Images) != 2 {
		t.Fatalf("同一张图贴两次只留一张: %+v", p)
	}
	nameA, nameB := p[0].Images[0].File, p[0].Images[1].File
	if !strings.HasSuffix(nameA, ".png") || !f.exists(nameA) || !f.exists(nameB) {
		t.Fatalf("文件应按内容哈希命名、写进图片目录: %v", names(p[0].Images))
	}

	if resp, _ := f.do(t, "GET", "/uploads/"+nameA, nil, ""); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("设了密码时没登录不能看图: %d", resp.StatusCode)
	}
	resp, got := f.do(t, "GET", "/uploads/"+nameA, nil, "pw")
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || resp.Header.Get("X-Content-Type-Options") != "nosniff" || got != string(a) {
		t.Fatalf("取图: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp, _ := f.do(t, "GET", "/uploads/hourensou.db", nil, "pw"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不是图片文件名的一律 404: %d", resp.StatusCode)
	}
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); !strings.Contains(body, `src="/uploads/`+nameA+`"`) {
		t.Fatal("反馈列表上要显示缩略图")
	}

	id := itoa(p[0].ID)
	if _, body := f.do(t, "GET", "/zh/message/"+id+"/edit", nil, "pw"); !strings.Contains(body, `name="drop" value="`+nameA+`"`) {
		t.Fatal("改反馈时能勾掉已有的图")
	}
	c := pngOf(t, 3)
	edit := url.Values{"about": {"new"}, "body": form["body"], "drop": {nameA}}
	if resp, _ := f.upload(t, "/zh/message/"+id+"/edit", edit, part{"c.png", c}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("改反馈: %d", resp.StatusCode)
	}
	m, _ := f.st.Message(p[0].ID)
	if len(m.Images) != 2 || m.Images[0].File != nameB {
		t.Fatalf("改完应剩 b 和新加的 c: %v", names(m.Images))
	}
	if !f.exists(nameA) {
		t.Fatal("刚写进去不久的文件先不删，免得删掉别的请求正要存的图")
	}

	f.age(t, nameA)
	if resp, _ := f.upload(t, "/zh/message/"+id+"/delete", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("删反馈: %d", resp.StatusCode)
	}
	if f.exists(nameA) {
		t.Fatal("没人用、又过了等待时间的文件要删掉")
	}
	if !f.exists(nameB) {
		t.Fatal("刚不用的文件等下一次清理")
	}
}

func TestClearImagesFromSettings(t *testing.T) {
	f := setup(t)
	task, _ := f.st.AddTask("/w/acme-site", "s1", store.Patch{Title: ptr("修按钮"), Status: ptr(store.Doing)})
	form := url.Values{"about": {itoa(task)}, "body": {strings.Repeat("字", 30)}}
	if resp, _ := f.upload(t, "/zh/message", form, part{"a.png", pngOf(t, 1)}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d", resp.StatusCode)
	}
	p, _ := f.st.Pending()
	name := p[0].Images[0].File
	f.age(t, name)
	f.st.Now = func() time.Time { return time.Date(2026, 12, 1, 16, 0, 0, 0, time.Local) }
	f.st.UpdateTask(task, "s1", store.Patch{Status: ptr(store.Done)})
	f.server.now = func() time.Time { return time.Date(2026, 12, 1, 17, 0, 0, 0, time.Local) }

	if resp := f.post(t, "/zh/settings/images/clear", url.Values{}, f.srv.URL); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("从局域网打开不能清理: %d", resp.StatusCode)
	}
	f.local = true
	if _, body := f.do(t, "GET", "/zh/settings", nil, "pw"); !strings.Contains(body, "现有 1 张图片") {
		t.Fatal("设置页要显示图片占用")
	}
	if resp := f.post(t, "/zh/settings/images/clear", url.Values{}, f.srv.URL); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("清理: %d", resp.StatusCode)
	}
	if f.exists(name) {
		t.Fatal("已完成任务的图片应删掉")
	}
	if _, body := f.do(t, "GET", "/zh/task/"+itoa(task), nil, "pw"); !strings.Contains(body, "1 张图片已清理") {
		t.Fatal("反馈文字保留，标出图片已清理")
	}
}

func TestImagesSwitchOffHidesFieldAndKeepsOldImages(t *testing.T) {
	f := setup(t)
	form := url.Values{"about": {"new"}, "body": {strings.Repeat("字", 30)}}
	f.upload(t, "/zh/message", form, part{"a.png", pngOf(t, 1)})
	p, _ := f.st.Pending()
	old := p[0].Images[0].File

	f.local = true
	if resp := f.post(t, "/zh/settings/images", url.Values{}, f.srv.URL); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("关开关: %d", resp.StatusCode)
	}
	f.local = false
	if _, body := f.do(t, "GET", "/zh/message", nil, "pw"); strings.Contains(body, `name="images"`) || !strings.Contains(body, `src="/uploads/`+old+`"`) {
		t.Fatal("关掉后表单不显示图片，已经传了的图照常显示")
	}
	if resp, _ := f.upload(t, "/zh/message", form, part{"b.png", pngOf(t, 2)}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("关掉后照样能提交文字: %d", resp.StatusCode)
	}
	if p, _ := f.st.Pending(); len(p) != 2 || len(p[1].Images) != 0 {
		t.Fatalf("关掉后不收新图: %+v", p)
	}
	edit := url.Values{"about": {"new"}, "body": form["body"], "drop": {old}}
	f.upload(t, "/zh/message/"+itoa(p[0].ID)+"/edit", edit)
	if m, _ := f.st.Message(p[0].ID); len(m.Images) != 1 || m.Images[0].File != old {
		t.Fatalf("关掉后改反馈，已有的图保持原样: %v", names(m.Images))
	}
}
