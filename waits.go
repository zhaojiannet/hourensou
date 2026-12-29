package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"

	"github.com/zhaojiannet/hourensou/internal/config"
	"github.com/zhaojiannet/hourensou/internal/store"
)

// resolveWaits 处理等的任务已经完成或取消的受阻任务。任务完成的途径很多（整理、复查、推送后自动完成、
// 命令行、编辑页），都在这里统一按结果看一遍，不在各处分别处理；等的任务可以在别的项目里。
func (s *summarizer) resolveWaits(ctx context.Context, cfg config.Config) {
	tasks, err := s.e.st.Tasks("")
	if err != nil {
		log.Printf("waits: %v", err)
		return
	}
	now := s.e.st.Now()
	for _, t := range tasks {
		if ctx.Err() != nil {
			return
		}
		if t.Status != store.Doing || t.WaitTask == 0 || cfg.Excluded(t.Project) || s.skip(t.Project) {
			continue
		}
		i := slices.IndexFunc(tasks, func(x store.Task) bool { return x.ID == t.WaitTask })
		if i < 0 || tasks[i].Status != store.Done && tasks[i].Status != store.Cancelled {
			continue
		}
		key := fmt.Sprintf("wait:%d", t.ID)
		if now.Before(s.retry[key]) {
			continue
		}
		if err := s.resolveWait(ctx, cfg, t, tasks[i]); err != nil {
			log.Printf("waits #%d: %v", t.ID, err)
			s.retry[key] = now.Add(summarizeRetry)
			continue
		}
		delete(s.retry, key)
	}
}

func (s *summarizer) resolveWait(ctx context.Context, cfg config.Config, t, target store.Task) error {
	tj, err := s.taskViews([]store.Task{t}, "", 5)
	if err != nil {
		return err
	}
	var b strings.Builder
	writeHeader(&b, cfg, t.Project, s.e.st.Now())
	fmt.Fprintf(&b, "受阻的任务（logs 是最近几条记录）：\n%s\n\n", tj)
	// 判断结果会写进受阻任务的进展，别人看得到，所以不能带上不公开、隐藏的任务的内容
	if cfg.Excluded(target.Project) || target.Private && !t.Private {
		fmt.Fprintf(&b, "它在等的任务不公开，只知道状态：%s\n", target.Status)
	} else {
		wj, err := s.taskViews([]store.Task{target}, "", 5)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "它在等的任务（项目：%s）：\n%s\n", cfg.Name(target.Project), wj)
	}
	var res summary
	if err := askModel(ctx, s.run, cfg.SummarizeModel(), waitSystem, b.String(), summarySchema, &res); err != nil {
		return fmt.Errorf("wait: %w", err)
	}
	ops := slices.DeleteFunc(res.Ops, func(o op) bool { return o.Action != "update" || o.ID != t.ID })
	label := fmt.Sprintf("wait #%d", t.ID)
	s.scrubMoney(ctx, cfg, label, ops)
	s.apply(cfg, label, "", t.Project, []store.Task{t}, nil, 0, ops, nil)
	// 模型没给 unblock 也要解除，不然这条每轮都会再问一遍
	cur, err := s.e.st.Task(t.ID)
	if err != nil {
		return err
	}
	if cur.Status == store.Doing && cur.WaitTask == target.ID {
		zero, empty := int64(0), ""
		p := store.Patch{WaitTask: &zero, By: store.ByAuto}
		if cur.WaitNote == t.WaitNote {
			p.WaitNote = &empty
		}
		return s.e.st.UpdateTask(t.ID, "", p)
	}
	return nil
}

const waitSystem = `你替一位开发者维护一个给别人看的工作进度看板。一条进行中的任务受阻，在等另一条任务，那条任务现在已经完成或取消了。你会拿到这两条任务和它们最近几条记录（另一条可能在别的项目里）。判断受阻的这条现在怎样：
- 它自己的部分早就做完，只是把剩下的交给了那条去做（比如定好需求和方案，交给别的会话、别的项目实现），那条完成了它也就办成了：标 done
- 它还有自己要做的（等那条做完再接着改、接着验证、接着上线），给 unblock，状态保持 doing，按实际给 stage
- 那条是取消了：看记录判断这条还做不做，拿不准就给 unblock、保持 doing

只更新受阻的这一条（action 用 update，id 用它的任务号），不新建，「只等对方」里剩下的那一步也不另建，这种保持 doing。log 用一句话写结果，40 字以内。

` + statusRules + `
` + logRules + `

` + writingRules
