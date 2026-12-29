package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/proc"
	"github.com/zhaojiannet/hourensou/internal/store"
)

const (
	closeReplies = 20
	closeCommits = 3 * 24 * time.Hour
	closeLimit   = 12000
)

// 会话的对话记录还有没整理的内容时先等 file 整理完，下一轮再收尾。
func (s *summarizer) closeEnded(ctx context.Context, cfg config.Config) {
	procs, err := s.e.st.Procs()
	if err != nil {
		log.Printf("close: %v", err)
		return
	}
	sessions, err := s.e.st.QueuedCloses()
	if err != nil {
		log.Printf("close: %v", err)
		return
	}
	alive := map[string]bool{}
	var dead []store.Proc
	for _, p := range procs {
		if s.alive(proc.Info{PID: p.PID, Started: p.Started}) {
			alive[p.Session] = true
			continue
		}
		dead = append(dead, p)
		if !slices.Contains(sessions, p.Session) {
			sessions = append(sessions, p.Session)
		}
	}
	for _, p := range dead {
		if alive[p.Session] {
			if err := s.e.st.ForgetProc(p.PID); err != nil {
				log.Printf("close %s: %v", p.Session, err)
			}
		}
	}
	now := s.e.st.Now()
	for _, session := range sessions {
		if ctx.Err() != nil {
			return
		}
		// 钩子报来时进程可能还没退出，等进程没了再收尾；接着恢复的会话也走这里
		if alive[session] {
			if err := s.e.st.CancelClose(session); err != nil {
				log.Printf("close %s: %v", session, err)
			}
			continue
		}
		key := "close " + session
		if now.Before(s.retry[key]) {
			continue
		}
		if path := s.transcriptOf(session); path != "" {
			fi, err := os.Stat(path)
			off, _, oerr := s.e.st.TranscriptOffset(path)
			if err == nil && oerr == nil && fi.Size() > off {
				continue
			}
		}
		if err := s.closeSession(ctx, cfg, session); err != nil {
			log.Printf("close %s: %v", session, err)
			s.retry[key] = now.Add(summarizeRetry)
			continue
		}
		delete(s.retry, key)
	}
}

func (s *summarizer) transcriptOf(session string) string {
	m, _ := filepath.Glob(filepath.Join(s.dir, "*", session+".jsonl"))
	if len(m) == 0 {
		return ""
	}
	return m[0]
}

// closeSession 在会话关掉后，把它登记、更新过还没完成的任务对照最后几轮回复看一遍：
// 用户多半做完了才关会话，关之前不一定会说「完成了」。收尾后不再看这个会话的进程。
func (s *summarizer) closeSession(ctx context.Context, cfg config.Config, session string) error {
	tasks, err := s.e.st.SessionTasks(session)
	if err != nil {
		return err
	}
	byRoot := map[string][]store.Task{}
	for _, t := range tasks {
		if !cfg.Excluded(t.Project) && !s.skip(t.Project) {
			byRoot[t.Project] = append(byRoot[t.Project], t)
		}
	}
	now := s.e.st.Now()
	records, err := s.e.st.LastReplies(session, closeReplies)
	if err != nil {
		return err
	}
	home, err := s.e.st.SessionProject(session)
	if err != nil {
		return err
	}
	if cfg.Excluded(home) || s.skip(home) {
		records = nil
	}
	for root, ts := range byRoot {
		commits, err := s.taskCommits(cfg, root, ts, now.Add(-closeCommits))
		if err != nil {
			return err
		}
		tj, err := s.taskViews(ts, session, 5)
		if err != nil {
			return err
		}
		var b strings.Builder
		writeHeader(&b, cfg, root, now)
		fmt.Fprintf(&b, "这个会话里登记、更新过、还没完成的任务（logs 是最近几条记录）：\n%s\n\n", tj)
		b.WriteString("最近几天相关仓库的提交：\n")
		writeCommits(&b, cfg, commits)
		b.WriteString("\n")
		if err := s.writeCorrections(&b, cfg); err != nil {
			return err
		}
		b.WriteString("这个会话最近几轮 Claude 的最后回复（较早的可能省略）：\n")
		b.WriteString(renderRecords(records, closeLimit))
		var res summary
		if err := askModel(ctx, s.run, cfg.SummarizeModel(), closeSystem, b.String(), summarySchema, &res); err != nil {
			return fmt.Errorf("close: %w", err)
		}
		ops := slices.DeleteFunc(existingOnly(res.Ops), func(o op) bool {
			return o.Action == "update" && !slices.ContainsFunc(ts, func(t store.Task) bool { return t.ID == o.ID })
		})
		s.scrubMoney(ctx, cfg, "close "+session, ops)
		s.apply(cfg, "close "+session, session, root, ts, commits, 0, ops, nil)
	}
	return s.e.st.ForgetSession(session)
}

func (s *summarizer) taskCommits(cfg config.Config, root string, tasks []store.Task, since time.Time) ([]commit, error) {
	linked, err := s.e.st.CommitRoots()
	if err != nil {
		return nil, err
	}
	roots := []string{root}
	for _, t := range tasks {
		for _, r := range linked[t.ID] {
			if !slices.Contains(roots, r) && !cfg.Excluded(r) {
				roots = append(roots, r)
			}
		}
	}
	var out []commit
	for _, r := range roots {
		out = append(out, gitCommits(r, since, reviewMaxCommit)...)
	}
	return out, nil
}

const closeSystem = `你替一位开发者维护一个给别人看的工作进度看板。一个 Claude Code 会话刚关掉了。你会拿到这个会话里登记、更新过、还没完成的任务（带最近几条记录），这个会话每轮 Claude 的最后回复，以及最近几天相关仓库的提交。

用户多半是做完了才关会话，关之前不一定会说「完成了」。逐条看这些任务：
- 回复显示这件事已经办成（改好了、发布了、上线了、核对过了、查清楚了、回答清楚了），只剩用户自己看一眼的，标 done
- 用户这边的活都做完了、只等对方的，按下面「只等对方」标 done
- 回复里明确还有没做完的部分、说了下次接着做、要等对方答复才能接着做的，保持原样，受阻的保持受阻
- 拿不准的保持原样

只能更新这些任务（action 用 update），除了「只等对方」里剩下的那一步，不新建。log 用一句话写这件事最后的结果，40 字以内；什么都不用改就返回空数组。

` + statusRules + `
` + logRules + `

` + writingRules
