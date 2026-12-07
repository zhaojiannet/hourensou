package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
)

const (
	authCookie = "hourensou_auth"
	// Chrome 把 cookie 有效期封顶在 400 天；每次访问都续一次，只要常来看就一直有效
	authMaxAge = 400 * 24 * 3600
)

// 登录页要用到的样式和图标，没登录也得能取到
var public = map[string]bool{"/favicon.svg": true, "/apple-touch-icon.png": true, "/static/style.css": true, "/static/app.js": true, "/login": true}

// authToken 由密码算出，cookie 里不存密码本身；改了密码，之前记住的登录全部失效。
func (s *Server) authToken() string {
	m := hmac.New(sha256.New, []byte(s.password))
	m.Write([]byte("hourensou login"))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Server) setAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: authCookie, Value: s.authToken(), Path: "/", MaxAge: authMaxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (s *Server) passwordOK(pw string) bool {
	// 比较前先取哈希，避免按长度泄露
	got, want := sha256.Sum256([]byte(pw)), sha256.Sum256([]byte(s.password))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

// auth：所有人共用一个密码，在页面中间的输入框里输一次，浏览器记住。
// 也认 Basic 头里的密码，钩子查 /healthz、调 /api/summarize 时这样带。
// 没设密码时 Handler 不套这一层，局域网内谁都能打开。
func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(authCookie); err == nil && hmac.Equal([]byte(c.Value), []byte(s.authToken())) {
			s.setAuthCookie(w)
			next.ServeHTTP(w, r)
			return
		}
		if _, pw, ok := r.BasicAuth(); ok && s.passwordOK(pw) {
			next.ServeHTTP(w, r)
			return
		}
		// 不发 WWW-Authenticate，浏览器就不会弹自己的密码框
		s.loginPage(w, r, r.URL.RequestURI(), false)
	})
}

type loginData struct {
	L     *Lang
	Build string
	Next  string
	Wrong bool
}

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request, next string, wrong bool) {
	code := langOfPath(next)
	if code == "" {
		code = s.guessLang(r)
	}
	data := loginData{L: s.langs[code], Build: s.build, Next: next, Wrong: wrong}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusUnauthorized)
	if err := s.pages["login"].ExecuteTemplate(w, "login", data); err != nil {
		log.Print(err)
	}
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	next := safeNext(r.PostFormValue("next"))
	if s.password == "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	if !s.passwordOK(r.PostFormValue("password")) {
		// 拖慢在局域网里逐个试密码
		time.Sleep(500 * time.Millisecond)
		s.loginPage(w, r, next, true)
		return
	}
	s.setAuthCookie(w)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// safeNext 只接受本站的路径，防止登录后被带到别的网站。
// 浏览器解析 Location 时会删掉制表符、换行，把「\」当「/」，「/\t/x」会变成「//x」跳到别的网站。
// 「#」也不收：http.Redirect 连「#」后面一起整理路径，「/x#/../y」会变成「/y」；next 来自 RequestURI，本来就没有「#」
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsAny(next, `\#`) || strings.ContainsFunc(next, unicode.IsControl) {
		return "/"
	}
	return next
}

// langOfPath 取路径里的语言代码，没有时返回空字符串。
func langOfPath(path string) string {
	for _, c := range langCodes {
		if path == "/"+c || strings.HasPrefix(path, "/"+c+"/") {
			return c
		}
	}
	return ""
}
