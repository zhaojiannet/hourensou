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
	// 收尾时看这个会话最近几天的回复、相关仓库最近几天的提交
	closeRecords = 3 * 24 * time.Hour
	closeCommits = 3 * 24 * time.Hour
	closeLimit   = 12000
)

// closeDead 给没跑 SessionEnd 钩子就没了的会话收尾（直接关掉终端窗口、进程被杀）。
// 会话的对话记录还有没整理的内容时先等 file 整理完，下一轮再收尾。
func (s *summarizer) closeDead(ctx context.Context, cfg config.Config) {
	procs, err := s.e.st.Procs()
	if err != nil {
		log.Printf("close: %v", err)
		return
	}
	for _, p := range procs {
		if ctx.Err() != nil || s.alive(proc.Info{PID: p.PID, Started: p.Started}) {
			continue
		}
		if path := s.transcriptOf(p.Session); path != "" {
			fi, err := os.Stat(path)
			off, _, oerr := s.e.st.TranscriptOffset(path)
			if err == nil && oerr == nil && fi.Size() > off {
				continue
			}
		}
		if err := s.closeSession(ctx, cfg, p.Session); err != nil {
			log.Printf("close %s: %v", p.Session, err)
		}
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
	for root, ts := range byRoot {
		records, err := s.e.st.Records(root, now.Add(-closeRecords).Unix())
		if err != nil {
			return err
		}
		records = slices.DeleteFunc(records, func(r store.Record) bool { return r.Session != session })
		commits := gitCommits(root, now.Add(-closeCommits), reviewMaxCommit)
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
		b.WriteString("这个会话每轮 Claude 的最后回复（较早的可能省略）：\n")
		b.WriteString(renderRecords(records, closeLimit))
		var res summary
		if err := askModel(ctx, s.run, cfg.SummarizeModel(), closeSystem, b.String(), summarySchema, &res); err != nil {
			return fmt.Errorf("close: %w", err)
		}
		ops := slices.DeleteFunc(res.Ops, func(o op) bool {
			return o.Action != "update" || !slices.ContainsFunc(ts, func(t store.Task) bool { return t.ID == o.ID })
		})
		s.scrubMoney(ctx, cfg, "close "+session, ops)
		s.apply(cfg, "close "+session, session, root, ts, commits, 0, ops, nil)
	}
	return s.e.st.ForgetSession(session)
}

const closeSystem = `你替一位开发者维护一个给别人看的工作进度看板。一个 Claude Code 会话刚关掉了。你会拿到这个会话里登记、更新过、还没完成的任务（带最近几条记录），这个会话每轮 Claude 的最后回复，以及最近几天相关仓库的提交。

用户多半是做完了才关会话，关之前不一定会说「完成了」。逐条看这些任务：
- 回复显示这件事已经办成（改好了、发布了、上线了、核对过了、查清楚了、回答清楚了），只剩用户自己看一眼的，标 done
- 回复里明确还有没做完的部分、说了下次接着做、在等别人或外部回复的，保持原样，受阻的保持受阻
- 拿不准的保持原样

只能更新这些任务（action 用 update），不新建。log 用一句话写这件事最后的结果，40 字以内；什么都不用改就返回空数组。

` + statusRules + `
` + logRules + `

` + writingRules
