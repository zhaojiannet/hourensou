package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/store"
)

const (
	maxImages     = 4
	maxImageBytes = 5 << 20
	// 提交反馈的请求体上限：图片之外留 1MB 给文字和 multipart 的分隔
	msgPostLimit = maxImages*maxImageBytes + 1<<20
	// KeepDoneImages 是任务完成后，挂在上面的反馈图片还留多久，跟 cmd_hook.go 的 keepRecord 一样长
	KeepDoneImages = 90 * 24 * time.Hour
	// 文件先写进图片目录、再存反馈，这段时间里没被引用的文件不算没人用
	sweepGrace = time.Hour
	tmpPrefix  = ".upload-"
)

// imageExts 是收的图片格式。SVG 里能带脚本，不收
var imageExts = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}

var imageName = regexp.MustCompile(`^[0-9a-f]{64}\.(png|jpg|gif|webp)$`)

type upload struct {
	name string
	data []byte
}

// readImages 读表单里新传的图片。格式按内容判断，不信浏览器报的；文件名取内容的哈希，have 里已有的和重复的只留一张。
// room 是这条反馈还能放几张。有错时返回给提交人看的错误
func readImages(r *http.Request, l *Lang, room int, have []string) ([]upload, []string) {
	if r.MultipartForm == nil {
		return nil, nil
	}
	var ups []upload
	var errs []string
	seen := map[string]bool{}
	for _, n := range have {
		seen[n] = true
	}
	for _, fh := range r.MultipartForm.File["images"] {
		if fh.Size > maxImageBytes {
			errs = append(errs, l.T("err_img_size", "name", fh.Filename, "mb", maxImageBytes>>20))
			continue
		}
		var b []byte
		f, err := fh.Open()
		if err == nil {
			b, err = io.ReadAll(f)
			f.Close()
		}
		if err != nil {
			errs = append(errs, l.T("err_img_type", "name", fh.Filename))
			continue
		}
		ext, ok := imageExts[http.DetectContentType(b)]
		if !ok {
			errs = append(errs, l.T("err_img_type", "name", fh.Filename))
			continue
		}
		sum := sha256.Sum256(b)
		name := hex.EncodeToString(sum[:]) + ext
		if seen[name] {
			continue
		}
		seen[name] = true
		ups = append(ups, upload{name, b})
	}
	if len(ups) > room {
		errs = append(errs, l.T("err_img_count", "max", maxImages))
	}
	return ups, errs
}

// writeImages 把图片写进图片目录，已经有的不重写
func (s *Server) writeImages(ups []upload) error {
	if len(ups) == 0 {
		return nil
	}
	dir := paths.Uploads(s.dataDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for _, u := range ups {
		p := filepath.Join(dir, u.name)
		if _, err := os.Stat(p); err == nil {
			// 没人用的旧文件也可能同名：刷新修改时间，免得 sweepImages 在反馈存好前删掉它
			now := time.Now()
			if err := os.Chtimes(p, now, now); err != nil {
				return err
			}
			continue
		}
		tmp, err := os.CreateTemp(dir, tmpPrefix+"*")
		if err != nil {
			return err
		}
		_, err = tmp.Write(u.data)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), p)
		}
		if err != nil {
			os.Remove(tmp.Name())
			return err
		}
	}
	return nil
}

func uploadNames(ups []upload) []store.Image {
	out := make([]store.Image, len(ups))
	for i, u := range ups {
		out[i] = store.Image{File: u.name}
	}
	return out
}

// liveImages 返回还没清理的图片文件名
func liveImages(imgs []store.Image) []string {
	var out []string
	for _, img := range imgs {
		if img.ClearedAt == 0 {
			out = append(out, img.File)
		}
	}
	return out
}

func (s *Server) image(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !imageName.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(paths.Uploads(s.dataDir), name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		s.fail(w, err)
		return
	}
	ext := filepath.Ext(name)
	for ct, e := range imageExts {
		if e == ext {
			w.Header().Set("Content-Type", ct)
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// 文件名就是内容的哈希，内容不会变
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// sweepImages 删掉图片目录里没有反馈在用的文件。只记日志不报错：调用它的删除、保存已经做完了
func (s *Server) sweepImages() {
	used, err := s.st.ImageFiles()
	if err != nil {
		log.Printf("sweep images: %v", err)
		return
	}
	dir := paths.Uploads(s.dataDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("sweep images: %v", err)
		}
		return
	}
	cutoff := time.Now().Add(-sweepGrace)
	for _, e := range entries {
		n := e.Name()
		if slices.Contains(used, n) || !imageName.MatchString(n) && !strings.HasPrefix(n, tmpPrefix) {
			continue
		}
		if info, err := e.Info(); err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("sweep images: %v", err)
		}
	}
}

// ClearImages 清理任务在 before 之前完成的反馈图片，返回清理了几张
func (s *Server) ClearImages(before time.Time) (int, error) {
	n, err := s.st.ClearDoneImages(before.Unix())
	if err != nil {
		return 0, err
	}
	s.sweepImages()
	return n, nil
}

// imageUsage 返回还在用的图片有几张、一共多大
func (s *Server) imageUsage() (int, int64, error) {
	used, err := s.st.ImageFiles()
	if err != nil {
		return 0, 0, err
	}
	var size int64
	for _, n := range used {
		if fi, err := os.Stat(filepath.Join(paths.Uploads(s.dataDir), n)); err == nil {
			size += fi.Size()
		}
	}
	return len(used), size, nil
}
