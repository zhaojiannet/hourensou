package web

import (
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/store"
)

// 这么多秒内打开过页面的访客标成「刚刚在看」。页面打开后不跟服务保持连接，只能这样估
const visitorRecent = 5 * 60

func remoteIP(r *http.Request) string {
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return ip
}

// recordVisit 记下别的电脑打开的一次页面，本机打开的不记
func (s *Server) recordVisit(r *http.Request) {
	ip := remoteIP(r)
	ua := r.Header.Get("User-Agent")
	if len(ua) > 500 {
		ua = ua[:500]
	}
	if err := s.st.AddVisit(store.Visit{IP: ip, Path: r.URL.Path, UA: ua}); err != nil {
		log.Printf("record visit: %v", err)
	}
}

// uaLabel 把 User-Agent 归成「浏览器 · 系统」，认不出的写「其他」。
// 判断有先后：Edge 的 UA 里也有 Chrome，Chrome 和 iPhone 的 UA 里也有 Safari、Mac OS X，Android 的也有 Linux。
// CUSTOM: 内网访客就这几种浏览器和系统，只为显示一个短标签，不值得引入 UA 解析库
func uaLabel(l *Lang, ua string) string {
	has := func(subs ...string) bool {
		for _, x := range subs {
			if strings.Contains(ua, x) {
				return true
			}
		}
		return false
	}
	var parts []string
	switch {
	case has("Edg/", "EdgiOS/", "EdgA/"):
		parts = append(parts, "Edge")
	case has("Firefox/", "FxiOS/"):
		parts = append(parts, "Firefox")
	case has("Chrome/", "CriOS/"):
		parts = append(parts, "Chrome")
	case has("Safari/"):
		parts = append(parts, "Safari")
	}
	switch {
	case has("iPhone"):
		parts = append(parts, "iPhone")
	case has("iPad"):
		parts = append(parts, "iPad")
	case has("Android"):
		parts = append(parts, "Android")
	case has("Windows"):
		parts = append(parts, "Windows")
	case has("Macintosh", "Mac OS X"):
		parts = append(parts, "macOS")
	case has("Linux"):
		parts = append(parts, "Linux")
	}
	if len(parts) == 0 {
		return l.T("ua_other")
	}
	return strings.Join(parts, " · ")
}

// 访问记录每页条数
const visitsPerPage = 100

type visitorRow struct {
	IP, Name, UA, UARaw, Last, Path string
	N                               int
	Recent                          bool
}

type visitRow struct {
	At, IP, Who, Path, UA, UARaw string
}

type visitorsPage struct {
	Notice   string
	Visitors []visitorRow
	Log      []visitRow
	// IP 不为空时访问记录只列这个 IP 的，Who 是它的名字或 IP
	IP, Who      string
	Total, Page  int
	Newer, Older string
}

func (s *Server) visitors(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	q := r.URL.Query()
	p := visitorsPage{IP: q.Get("ip"), Page: 1}
	if q.Get("ok") != "" {
		p.Notice = l.T("visitors_saved")
	}
	if n, err := strconv.Atoi(q.Get("page")); err == nil && n > 1 {
		p.Page = n
	}
	name := func(ip string) string {
		if n := cfg.Visitors[ip]; n != "" {
			return n
		}
		return ip
	}
	now := s.now()
	at := func(unix int64) string { return MDHM(time.Unix(unix, 0).In(now.Location())) }
	vs, err := s.st.Visitors()
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, v := range vs {
		p.Visitors = append(p.Visitors, visitorRow{IP: v.Last.IP, Name: cfg.Visitors[v.Last.IP], UA: uaLabel(l, v.Last.UA), UARaw: v.Last.UA,
			Last: at(v.Last.At), Path: v.Last.Path, N: v.N, Recent: now.Unix()-v.Last.At < visitorRecent})
	}
	if p.Total, err = s.st.CountVisits(p.IP); err != nil {
		s.fail(w, err)
		return
	}
	rows, err := s.st.Visits(p.IP, visitsPerPage, (p.Page-1)*visitsPerPage)
	if err != nil {
		s.fail(w, err)
		return
	}
	for _, v := range rows {
		p.Log = append(p.Log, visitRow{At: at(v.At), IP: v.IP, Who: name(v.IP), Path: v.Path, UA: uaLabel(l, v.UA), UARaw: v.UA})
	}
	if p.IP != "" {
		p.Who = name(p.IP)
	}
	page := func(n int) string {
		v := url.Values{}
		if p.IP != "" {
			v.Set("ip", p.IP)
		}
		if n > 1 {
			v.Set("page", strconv.Itoa(n))
		}
		if len(v) == 0 {
			return l.Base() + "/settings/visitors#log"
		}
		return l.Base() + "/settings/visitors?" + v.Encode() + "#log"
	}
	if p.Page > 1 {
		p.Newer = page(p.Page - 1)
	}
	if p.Page*visitsPerPage < p.Total {
		p.Older = page(p.Page + 1)
	}
	s.render(w, r, l, http.StatusOK, "visitors", l.T("set_tab_visitors"), "settings", p)
}

// saveVisitors 存给访客 IP 起的名字，留空就是不起名
func (s *Server) saveVisitors(w http.ResponseWriter, r *http.Request, l *Lang) {
	cfg, ok := s.config(w)
	if !ok {
		return
	}
	f := r.PostForm
	cfg.Visitors = map[string]string{}
	for _, ip := range f["ip"] {
		if n := strings.TrimSpace(f.Get("name:" + ip)); n != "" {
			cfg.Visitors[ip] = n
		}
	}
	if err := cfg.Save(s.dataDir); err != nil {
		s.fail(w, err)
		return
	}
	http.Redirect(w, r, l.Base()+"/settings/visitors?ok=1", http.StatusSeeOther)
}
