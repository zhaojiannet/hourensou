package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"path/filepath"
	"slices"
	"time"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
	"github.com/zhaojiannet/hourensou/internal/transcript"
)

const (
	// 一次给模型一批，同一批里互相比着定，级别更稳
	rateBatch = 10
	// 会话里两条记录隔得比这久，算人离开了，不计入时长
	rateIdleGap = 15 * time.Minute
	rateMaxLogs = 80
	// 用 opus：它定的级别跟使用者自己打的分基本一致，sonnet 有一半差一级。一批最多 10 个任务只调一次，调用不多
	rateModel = "opus"
)

// rater 给完成的任务定 1–6 级工作量。光看进展条数、提交、时长这些数字定不准：
// 数字差不多的两件事，从零做的新功能和整理数据感觉上差一级，所以把数字和进展内容一起交给模型定。
type rater struct {
	e   *env
	run runModel
	// dir 是 Claude Code 存会话记录的 projects 目录
	dir string
	// countLines 定级前补算提交的改动行数，见 web.Server.CountLines
	countLines func() error
	retry      time.Time
}

func (r *rater) loop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if now := time.Now(); !now.Before(r.retry) {
			if err := r.tick(ctx); err != nil {
				log.Printf("rate: %v", err)
				r.retry = now.Add(summarizeRetry)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (r *rater) tick(ctx context.Context) error {
	cfg, err := config.Load(r.e.dataDir)
	if err != nil {
		return err
	}
	if cfg.SummarizeOff {
		return nil
	}
	todo, err := r.e.st.Unrated()
	if err != nil {
		return err
	}
	// 先去掉隐藏项目的再截取一批，不然它们一直排在前面，后面的任务轮不到
	todo = slices.DeleteFunc(todo, func(t store.Task) bool { return cfg.Excluded(t.Project) })
	if len(todo) == 0 {
		return nil
	}
	if err := r.countLines(); err != nil {
		return err
	}
	todo = todo[:min(len(todo), rateBatch)]
	if err := r.batch(ctx, todo); err != nil {
		return err
	}
	log.Printf("rate: %d tasks", len(todo))
	return nil
}

// rateFacts 是交给模型的一个任务。会话时长、提问次数和子代理用量按进展时间分到任务上，Shared 是同一会话里还关联着几件别的事。
type rateFacts struct {
	ID      int      `json:"id"`
	Title   string   `json:"title"`
	Project string   `json:"project"`
	Logs    []string `json:"logs"`
	Commits int      `json:"commits"`
	Lines   int      `json:"lines"`
	Minutes int      `json:"session_minutes"`
	Prompts int      `json:"prompts"`
	Agents  int      `json:"subagents"`
	Tokens  int      `json:"subagent_output_tokens"`
	Days    int      `json:"days"`
	Shared  int      `json:"shared_with_tasks"`
}

func (r *rater) batch(ctx context.Context, tasks []store.Task) error {
	loads, err := r.e.st.Workloads()
	if err != nil {
		return err
	}
	cache := map[string]*sessionWork{}
	list := make([]rateFacts, len(tasks))
	for i, t := range tasks {
		f, err := r.facts(t, loads[t.ID], cache)
		if err != nil {
			return err
		}
		f.ID = i
		list[i] = f
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	var res struct {
		Items []struct {
			ID    int `json:"id"`
			Level int `json:"level"`
		} `json:"items"`
	}
	if err := askModel(ctx, r.run, rateModel, rateSystem, string(b), rateSchema, &res); err != nil {
		return fmt.Errorf("rate: %w", err)
	}
	for _, it := range res.Items {
		if it.ID < 0 || it.ID >= len(tasks) {
			continue
		}
		t := tasks[it.ID]
		if err := r.e.st.SetLoad(t.ID, it.Level, t.DoneAt); err != nil {
			log.Printf("rate #%d: %v", t.ID, err)
		}
	}
	return nil
}

func (r *rater) facts(t store.Task, w store.Workload, cache map[string]*sessionWork) (rateFacts, error) {
	f := rateFacts{Title: t.Title, Project: filepath.Base(t.Project), Lines: w.Lines}
	logs, err := r.e.st.Logs(t.ID)
	if err != nil {
		return f, err
	}
	days := map[string]bool{}
	for _, l := range slices.Backward(logs) {
		if l.Text == "" {
			continue
		}
		at := time.Unix(l.At, 0)
		days[at.Format(time.DateOnly)] = true
		f.Logs = append(f.Logs, at.Format(transcript.Stamp)+" "+transcript.Clip(l.Text, 200))
	}
	if n := len(f.Logs); n > rateMaxLogs {
		f.Logs = f.Logs[n-rateMaxLogs:]
	}
	f.Days = len(days)
	commits, err := r.e.st.Commits(t.ID)
	if err != nil {
		return f, err
	}
	f.Commits = len(commits)
	sessions, err := r.e.st.TaskSessions(t.ID)
	if err != nil {
		return f, err
	}
	var mins, prompts, agents, tokens float64
	for _, id := range sessions {
		sw, ok := cache[id]
		if !ok {
			if sw, err = r.sessionWork(id); err != nil {
				return f, err
			}
			cache[id] = sw
		}
		mins += sw.minutes[t.ID]
		prompts += sw.prompts[t.ID]
		agents += sw.agents[t.ID]
		tokens += sw.tokens[t.ID]
		f.Shared = max(f.Shared, sw.tasks-1)
	}
	f.Minutes, f.Prompts = int(mins+0.5), int(prompts+0.5)
	f.Agents, f.Tokens = int(agents+0.5), int(tokens+0.5)
	return f, nil
}

// sessionWork 是一个会话的时长、提问、子代理个数和子代理输出 token 按任务分开后的结果。
type sessionWork struct {
	tasks   int
	minutes map[int64]float64
	prompts map[int64]float64
	agents  map[int64]float64
	tokens  map[int64]float64
}

// sessionWork 读会话记录，把每段时长、每次提问分给紧接着写进展的任务：进展是边做边记的，
// 一段活干完才写那条进展。同一时刻写进展的几个任务平分；最后一条进展之后的算给最后那批。
// 会话里还没有任何进展时，平分给会话关联的所有任务。子代理按它开始的时间、每次回复的 token 按回复的时间，同样分。
// 子代理的记录在 <会话号>/subagents/ 下面，主会话记录里看不到它们做了多少。
func (r *rater) sessionWork(id string) (*sessionWork, error) {
	sw := &sessionWork{minutes: map[int64]float64{}, prompts: map[int64]float64{}, agents: map[int64]float64{}, tokens: map[int64]float64{}}
	logs, err := r.e.st.SessionLogs(id)
	if err != nil {
		return nil, err
	}
	all, err := r.e.st.TasksOfSession(id)
	if err != nil {
		return nil, err
	}
	sw.tasks = len(all)
	paths, err := filepath.Glob(filepath.Join(r.dir, "*", id+".jsonl"))
	if err != nil || len(paths) == 0 {
		return sw, err
	}
	c, _, err := transcript.Read(paths[0], 0)
	if err != nil {
		return nil, err
	}
	if len(c.Items) == 0 {
		return sw, nil
	}
	owner := func(at time.Time) []int64 {
		var out []int64
		for i, l := range logs {
			if l.At < at.Unix() {
				continue
			}
			for _, m := range logs[i:] {
				if m.At != l.At {
					break
				}
				out = append(out, m.TaskID)
			}
			return out
		}
		if len(logs) > 0 {
			last := logs[len(logs)-1].At
			for _, m := range logs {
				if m.At == last {
					out = append(out, m.TaskID)
				}
			}
			return out
		}
		return all
	}
	add := func(m map[int64]float64, at time.Time, v float64) {
		o := owner(at)
		for _, t := range o {
			m[t] += v / float64(len(o))
		}
	}
	for i, it := range c.Items {
		if it.Kind == transcript.User {
			add(sw.prompts, it.At, 1)
		}
		if i == 0 {
			continue
		}
		if gap := it.At.Sub(c.Items[i-1].At); gap > 0 && gap <= rateIdleGap {
			add(sw.minutes, it.At, gap.Minutes())
		}
	}
	// Workflow 派出的子代理记录在 subagents/workflows/<wf_id>/ 下，同一目录的 journal.jsonl 不是子代理的，只认 agent-*.jsonl。
	// 读不了的目录和记录只记日志、跳过：报错会让这一批任务每分钟重试，一直定不了级别
	var subs []string
	filepath.WalkDir(filepath.Join(filepath.Dir(paths[0]), id, "subagents"), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				log.Printf("rate: %s: %v", p, err)
			}
			if d == nil || d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if ok, _ := filepath.Match("agent-*.jsonl", d.Name()); ok && !d.IsDir() {
			subs = append(subs, p)
		}
		return nil
	})
	for _, p := range subs {
		outs, err := transcript.Outputs(p)
		if err != nil {
			log.Printf("rate: %s: %v", p, err)
			continue
		}
		if len(outs) == 0 {
			continue
		}
		add(sw.agents, outs[0].At, 1)
		for _, o := range outs {
			add(sw.tokens, o.At, float64(o.Tokens))
		}
	}
	return sw, nil
}

// rateSystem 里的参照是虚构的，只用来给模型定尺度；改参照时级别要跟前面各级的说明一致。
const rateSystem = `你给一个人做完的工作任务定工作量，1 到 6 级，按这个人自己干下来的感受定，不按代码量。
- 1：很小。改几处文字或资料、查一个小问题、整理一批数据，通常 1 小时以内。
- 2：一般，最常见。给现有功能加个选项、修一个要几处配合的问题、重排一块界面，几十分钟到大半天。
- 3：稍多。新做一个中等的功能，或调整数据结构并理清相关业务规则，通常一整天或跨两天。
- 4：较大，少见。从零做一个新系统，或牵动很多模块的改造，通常连着几天。
- 5：很大，很少。连续很多天的大项目。
- 6：超量，极少。花的时间和用量远超前面各级：比如一件事里派出几十个子代理反复调研、出方案，子代理输出几百万 token。

参照：
- 改几处页面文案，10 分钟，没有提交 → 1
- 修正一批帮助文档里的错字，20 分钟，没有提交 → 1
- 给一批旧照片补上拍摄日期，12 条进展，1 次提交 200 行，约 40 分钟 → 1
- 给编辑器加一个字号选项并记住上次的选择，2 次提交 400 行，约 1.5 小时 → 2
- 设置页重新排版、换一套配色，3 次提交 1500 行，约 4 小时，1 天 → 2
- 给笔记加历史版本并理清恢复规则，6 次提交 2500 行，约 6 小时，1 天 → 3
- 评论支持回复和表情、从通知直接跳到那条评论，5 次提交 1200 行，约 4.5 小时，提问 40 次，2 天 → 3
- 新做读书打卡和月度统计，7 次提交 6000 行，约 7 小时，2 天 → 3
- 从零做一个食谱分享网站，4 次提交 9000 行，约 12 小时，3 天 → 4
- 逐个排查一个大型系统所有业务环节的易用性问题并为每个环节写改进方案，子代理 30 个、输出 400 万 token，90 条进展，1 天 → 6

输入是一组任务，字段：title 标题，project 项目，logs 进展（时间 内容），commits 提交次数，lines 改动行数，
session_minutes 会话时长（分钟），prompts 提问次数，subagents 派出的子代理个数，subagent_output_tokens 子代理一共输出的 token 数，
days 进展跨了几天，shared_with_tasks 同一会话里还关联着几件别的事。
- 进展条数、改动行数只作参考：改动行数里可能有生成的文件，进展记得勤不代表活多。
- 会话时长、提问次数和子代理用量是按进展时间分给任务的；shared_with_tasks 大于 0 时可能分得不准，少看它，多看进展内容。
- 会话时长只算主会话，子代理是并行干活的，时长里看不出来；子代理用量大时按子代理用量定。
- 调研、排查、沟通类的事没有提交也正常，按实际花的力气定。
- 一批里的任务互相比着定。整体上 2 最多，1 和 3 差不多，4 少见，5 很少，6 极少。
每个任务都给出 level。`

const rateSchema = `{"type":"object","required":["items"],"additionalProperties":false,"properties":{"items":{"type":"array","items":{"type":"object","required":["id","level"],"additionalProperties":false,"properties":{"id":{"type":"integer"},"level":{"type":"integer","minimum":1,"maximum":6}}}}}}`
