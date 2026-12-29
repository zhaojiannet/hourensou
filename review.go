package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
	"github.com/zhaojiannet/hourensou/internal/transcript"
)

const (
	metaReview = "review_date"
	// 复查时看最近几天的回复和提交
	reviewRecords   = 3 * 24 * time.Hour
	reviewCommits   = 14 * 24 * time.Hour
	reviewMaxCommit = 40
	reviewLimit     = 40000
	recordMax       = 1500
	reviewReplies   = 3
	replyMax        = 600
)

// maybeReview 每天一次，把各项目没完成的任务对照最近的回复和提交复查一遍，改正不对的状态和进度。
// 整理只在会话有新内容时看得到任务，会话不再提的任务靠这里改正。
func (s *summarizer) maybeReview(ctx context.Context, cfg config.Config) {
	now := s.e.st.Now().Local()
	today := now.Format("2006-01-02")
	// 每天设定的钟点之后复查一次，赶在上班看进度页之前；服务没开着就等开了再补
	if s.reviewNow.Swap(false) {
		clear(s.reviewed)
	} else {
		if now.Hour() < cfg.Review() || now.Before(s.retry[metaReview]) {
			return
		}
		if done, err := s.e.st.Meta(metaReview); err != nil || done == today {
			return
		}
	}
	projects, err := s.e.st.Projects()
	if err != nil {
		log.Printf("review: %v", err)
		return
	}
	failed := false
	for _, root := range projects {
		if ctx.Err() != nil {
			return
		}
		if cfg.Excluded(root) || s.skip(root) {
			continue
		}
		if s.reviewed[root] == today {
			continue
		}
		if err := s.review(ctx, cfg, root); err != nil {
			log.Printf("review %s: %v", root, err)
			failed = true
			continue
		}
		s.reviewed[root] = today
	}
	if failed {
		s.retry[metaReview] = now.Add(summarizeRetry)
		return
	}
	if err := s.e.st.SetMeta(metaReview, today); err != nil {
		log.Printf("review: %v", err)
	}
}

func (s *summarizer) review(ctx context.Context, cfg config.Config, root string) error {
	tasks, err := s.e.st.Tasks(root)
	if err != nil {
		return err
	}
	tasks = slices.DeleteFunc(tasks, func(t store.Task) bool { return t.Status == store.Done || t.Status == store.Cancelled })
	var public, private []store.Task
	for _, t := range tasks {
		if t.Private {
			private = append(private, t)
		} else {
			public = append(public, t)
		}
	}
	hidden, err := s.e.st.PrivateSessions()
	if err != nil {
		return err
	}
	if err := s.reviewTasks(ctx, cfg, root, public, hidden); err != nil {
		return err
	}
	return s.reviewTasks(ctx, cfg, root, private, nil)
}

func (s *summarizer) reviewTasks(ctx context.Context, cfg config.Config, root string, tasks []store.Task, skipSessions []string) error {
	if len(tasks) == 0 {
		return nil
	}
	now := s.e.st.Now()
	commits, err := s.taskCommits(cfg, root, tasks, now.Add(-reviewCommits))
	if err != nil {
		return err
	}
	records, err := s.e.st.Records(root, now.Add(-reviewRecords).Unix())
	if err != nil {
		return err
	}
	records = slices.DeleteFunc(records, func(r store.Record) bool { return slices.Contains(skipSessions, r.Session) })
	tj, err := s.taskViews(tasks, "", 5)
	if err != nil {
		return err
	}
	var b strings.Builder
	writeHeader(&b, cfg, root, now)
	fmt.Fprintf(&b, "这个项目没完成的任务（logs 是最近几条记录；auto_done 为 true 的在等推送、构建，由程序自动完成）：\n%s\n\n", tj)
	b.WriteString("最近两周的提交：\n")
	writeCommits(&b, cfg, commits)
	b.WriteString("\n")
	if err := s.writeCorrections(&b, cfg); err != nil {
		return err
	}
	replies, err := s.e.st.OpenTaskReplies(root, reviewReplies)
	if err != nil {
		return err
	}
	replies = slices.DeleteFunc(replies, func(r store.SessionReplies) bool {
		mine := slices.ContainsFunc(tasks, func(t store.Task) bool { return slices.Contains(r.Tasks, t.ID) })
		return !mine || len(r.Replies) == 0 || slices.Contains(skipSessions, r.Session) || cfg.Excluded(r.Project) || s.skip(r.Project)
	})
	b.WriteString("每条没完成的任务所在会话的最后几轮回复，不管过了多久：\n")
	b.WriteString(renderReplies(replies))
	b.WriteString("\n")
	if err := s.writeElsewhere(&b, cfg, root, tasks, now.Add(-reviewRecords).Unix()); err != nil {
		return err
	}
	b.WriteString("最近三天 Claude 在这个项目各会话里每轮的最后回复（较早的可能省略）：\n")
	b.WriteString(renderRecords(records, reviewLimit))
	var res summary
	if err := askModel(ctx, s.run, cfg.SummarizeModel(), reviewSystem, b.String(), summarySchema, &res); err != nil {
		return fmt.Errorf("review: %w", err)
	}
	ops := existingOnly(res.Ops, tasks)
	s.scrubMoney(ctx, cfg, "review", ops)
	s.apply(cfg, "review", "", root, tasks, commits, 0, ops, nil)
	return nil
}

func (s *summarizer) writeElsewhere(b *strings.Builder, cfg config.Config, root string, tasks []store.Task, since int64) error {
	if !slices.ContainsFunc(tasks, func(t store.Task) bool { return t.WaitNote != "" || t.Todo != "" || t.Leftover() }) {
		return nil
	}
	all, err := s.e.st.Tasks("")
	if err != nil {
		return err
	}
	logs, err := s.e.st.LogsSince(since)
	if err != nil {
		return err
	}
	b.WriteString("最近三天别的项目里各任务的进展：\n")
	for _, l := range logs {
		i := slices.IndexFunc(all, func(t store.Task) bool { return t.ID == l.TaskID })
		if i < 0 || l.Text == "" {
			continue
		}
		t := all[i]
		if t.Project == root || t.Private || cfg.Excluded(t.Project) || s.skip(t.Project) {
			continue
		}
		fmt.Fprintf(b, "[%s] %s「%s」：%s\n", time.Unix(l.At, 0).Local().Format(transcript.Stamp), cfg.Name(t.Project), t.Title, l.Text)
	}
	b.WriteString("\n")
	return nil
}

func renderReplies(sessions []store.SessionReplies) string {
	if len(sessions) == 0 {
		return "（没有）\n"
	}
	var b strings.Builder
	for _, s := range sessions {
		b.WriteString("任务")
		for _, id := range s.Tasks {
			fmt.Fprintf(&b, " #%d", id)
		}
		b.WriteString("：\n")
		for _, r := range s.Replies {
			fmt.Fprintf(&b, "[%s] %s\n", time.Unix(r.At, 0).Local().Format(transcript.Stamp), transcript.Clip(r.Text, replyMax))
		}
	}
	return b.String()
}

// renderRecords 从新往旧取，总长不超过 limit 个字，再按时间先后排。
func renderRecords(records []store.Record, limit int) string {
	var picked []string
	total := 0
	for i := len(records) - 1; i >= 0; i-- {
		line := "[" + time.Unix(records[i].At, 0).Local().Format(transcript.Stamp) + "] " + transcript.Clip(records[i].Text, recordMax) + "\n"
		if total += len([]rune(line)); total > limit {
			break
		}
		picked = append(picked, line)
	}
	if len(picked) == 0 {
		return "（没有）\n"
	}
	slices.Reverse(picked)
	return strings.Join(picked, "")
}

const reviewSystem = `你替一位开发者维护一个给别人看的工作进度看板。现在是每天早上的复查：你会拿到一个项目所有没完成的任务（带最近几条记录）、最近两周的提交、每条任务所在会话的最后几轮回复，别的项目里各任务最近三天的进展，最近三天 Claude 在这个项目各会话里的回复。找出状态、阶段、受阻、进度明显跟实际不符的任务，改正它们。

要改的典型情况：
- 记录或回复显示已经做完、提交了，任务还是 doing
- 阶段落后了，比如已经验证过了还是 verify
- 受阻在等的事已经有结果了（对方回复了、等的任务完成了，也可能是在别的项目里办成的），给 unblock
- planned、scheduled 的任务其实已经开始做了（stage 是 verify 的是按下面「尾巴」移过去的，除外）
- 用户说以后再做的事记成了 doing
- 进度明显跟记录对不上
- 回复里说了要用户做哪一步、之后没有做过的迹象，任务还没写 todo；todo 写的那步已经做了（也可能是在别的项目里做的），给 todo_done

有 wait_note 的 doing 任务逐条判断一次，不用等有新消息：标题说的事用户这边做完了没有。做完了、只剩对方审核或答复的，按下面「只等对方」标 done，对方答复后还有一小步的同时另建；主要的活还没做、要等答复才能做的保持受阻。

其余 doing 任务（auto_done 的除外）也逐条判断一次：先看标题说的事做成了没有，再看还剩什么。做成了、什么都不剩的标 done；做成了、todo 或记录里剩下的只是尾巴的，按下面「尾巴」改；没做成的保持 doing。

其他的没有把握不改，没有证据就保持原样；「好几天没动静」本身不是改状态的理由。只能更新现有任务（action 用 update），除了「只等对方」里剩下的那一步，不新建。log 用一句话说明为什么改，40 字以内；什么都不用改就返回空数组。

` + statusRules + `
` + writingRules
