package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/zhaojiannet/hourensou/internal/activity"
	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/store"
	"github.com/zhaojiannet/hourensou/internal/web"
)

const (
	passwordEnv     = "CLAUDE_PLUGIN_OPTION_WEB_PASSWORD"
	activityRefresh = 5 * time.Minute
)

func pagePassword(c config.Config) string {
	if c.NoPassword {
		return ""
	}
	return os.Getenv(passwordEnv)
}

func cmdServe(args []string) error {
	e, err := openEnv()
	if err != nil {
		return err
	}
	defer e.close()
	// 先占端口再写进程号：端口被占时写了进程号，退出时又删掉，跑着的那个服务的进程号就丢了，stopServer 再也停不掉它
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", e.cfg.Port))
	if err != nil {
		return err
	}
	defer ln.Close()
	srv, err := web.New(e.st, e.dataDir, pagePassword(e.cfg), build)
	if err != nil {
		return err
	}
	col := &activity.Collector{GH: activity.RunGH, CF: &activity.Cloudflare{Run: activity.RunCF}, Archive: archive{e.st}}
	if w := loadWorkers(e.dataDir); len(w) > 0 {
		col.SeedWorkers(w)
	}
	srv.Activity = col
	pidFile := paths.ServePID(e.dataDir)
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		return err
	}
	defer removeIfMine(pidFile)

	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var restart atomic.Bool
	go watchActivity(ctx, e, col)
	sum, err := newSummarizer(e)
	if err != nil {
		return err
	}
	go sum.loop(ctx)
	tr := &translator{e: e, run: runClaude}
	go tr.loop(ctx)
	go (&rater{e: e, run: runClaude, dir: sum.dir, countLines: srv.CountLines}).loop(ctx)
	go clearImages(ctx, srv)
	srv.Ops = web.Ops{EditTask: e.editTask, ReviewNow: sum.ReviewNow, Summarize: sum.Now, Untranslated: tr.Untranslated, PasswordSet: os.Getenv(passwordEnv) != "",
		// 两条登录检查各要一秒左右，设置页每次打开都查，同时跑
		Connections: func(ctx context.Context) (web.CLIStatus, web.CLIStatus) {
			var gh, cf web.CLIStatus
			var wg sync.WaitGroup
			wg.Go(func() { cf = cliStatus(ctx, "cf", "auth", "whoami") })
			wg.Go(func() { gh = cliStatus(ctx, "gh", "auth", "status") })
			wg.Wait()
			cf.Workers, cf.Err = len(col.Workers()), col.CFError()
			gh.Repos = col.Repos()
			return gh, cf
		}}
	go func() {
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
			case <-tick.C:
				if !pluginEnabled(e.dataDir) {
					log.Print("plugin disabled or uninstalled, exiting")
				} else if c, err := config.Load(e.dataDir); err == nil && (c.Port != e.cfg.Port || c.NoPassword != e.cfg.NoPassword) {
					log.Printf("config changed (port %d, no_password %v), restarting", c.Port, c.NoPassword)
					restart.Store(true)
				} else {
					continue
				}
			}
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			hs.Shutdown(sctx)
			cancel()
			return
		}
	}()
	log.Printf("hourensou %s listening on %s", build, ln.Addr())
	if err := hs.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if restart.Load() {
		removeIfMine(pidFile)
		e.close()
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		return syscall.Exec(exe, os.Args, os.Environ())
	}
	return nil
}

// clearImages 启动时和之后每小时清理一次完成满 web.KeepDoneImages 的任务的反馈图片
func clearImages(ctx context.Context, srv *web.Server) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		if n, err := srv.ClearImages(time.Now().Add(-web.KeepDoneImages)); err != nil {
			log.Printf("clear images: %v", err)
		} else if n > 0 {
			log.Printf("clear images: %d", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// watchActivity 每 5 分钟重新拉提交、推送、构建记录，每分钟把在等推送、部署的任务往前推。
func watchActivity(ctx context.Context, e *env, col *activity.Collector) {
	var last time.Time
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if time.Since(last) >= activityRefresh {
			last = time.Now()
			refreshActivity(ctx, e, col)
		}
		advance(e.st, col)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func refreshActivity(ctx context.Context, e *env, col *activity.Collector) {
	cfg, err := config.Load(e.dataDir)
	if err != nil {
		log.Print(err)
		return
	}
	roots, err := e.st.Projects()
	if err != nil {
		log.Print(err)
		return
	}
	// 只在别的项目的会话里改过的仓库没有自己的任务和会话，advance 等它的构建也要靠这里拉
	byTask, err := e.st.CommitRoots()
	if err != nil {
		log.Print(err)
		return
	}
	for _, rs := range byTask {
		roots = append(roots, rs...)
	}
	slices.Sort(roots)
	roots = slices.DeleteFunc(slices.Compact(roots), cfg.Excluded)
	col.Refresh(ctx, roots, web.Monday(time.Now()))
	if w := col.Workers(); w != nil {
		if err := saveWorkers(e.dataDir, w); err != nil {
			log.Print(err)
		}
	}
}

// cliStatus 看命令装了没有，再跑一下查登录状态的子命令，退出码为 0 就算登录了。
func cliStatus(ctx context.Context, name string, check ...string) web.CLIStatus {
	if _, err := exec.LookPath(name); err != nil {
		return web.CLIStatus{}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return web.CLIStatus{Installed: true, LoggedIn: exec.CommandContext(ctx, name, check...).Run() == nil}
}

func removeIfMine(pidFile string) {
	if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) == strconv.Itoa(os.Getpid()) {
		os.Remove(pidFile)
	}
}

// pluginEnabled 看 settings.json 的 enabledPlugins 里 hourensou 还在不在、有没有停用。
// 读不到文件或字段时当作启用，宁可多跑也不误停。
func pluginEnabled(dataDir string) bool {
	// 用 --plugin-dir 临时加载时，数据目录以 -inline 结尾，settings.json 里不会有这个插件
	if strings.HasSuffix(filepath.Base(dataDir), "-inline") {
		return true
	}
	dir, err := paths.ClaudeDir()
	if err != nil {
		return true
	}
	b, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		return true
	}
	var s struct {
		EnabledPlugins map[string]bool `json:"enabledPlugins"`
	}
	if err := json.Unmarshal(b, &s); err != nil || s.EnabledPlugins == nil {
		return true
	}
	for k, v := range s.EnabledPlugins {
		if strings.HasPrefix(k, "hourensou@") {
			return v
		}
	}
	return false
}

// editTask 是页面上手工改任务：跟命令行一样，标成完成又挂着没上线的提交时，先改成等待，上线后自动完成。
func (e *env) editTask(id int64, p store.Patch) error {
	t, err := e.st.Task(id)
	if err != nil {
		return err
	}
	if _, err := e.holdUpdate(t, &p); err != nil {
		return err
	}
	return e.st.UpdateTask(id, "", p)
}

// archive 把采集到的推送、构建存进数据库。
type archive struct{ st *store.Store }

func (a archive) SavePushes(root string, pushes map[string]time.Time) error {
	return a.st.SavePushes(root, pushes)
}

func (a archive) Pushes(root string) ([]time.Time, error) { return a.st.Pushes(root) }

func (a archive) SaveBuilds(root string, builds []activity.Build) error {
	recs := make([]store.BuildRec, len(builds))
	for i, b := range builds {
		recs[i] = store.BuildRec{ID: b.ID, At: b.At, Outcome: b.Outcome, Commit: b.Commit}
	}
	return a.st.SaveBuilds(root, recs)
}

func (a archive) Builds(root string) ([]activity.Build, error) {
	recs, err := a.st.Builds(root)
	if err != nil {
		return nil, err
	}
	out := make([]activity.Build, len(recs))
	for i, r := range recs {
		out[i] = activity.Build{ID: r.ID, At: r.At, Outcome: r.Outcome, Commit: r.Commit}
	}
	return out, nil
}
