package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/store"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

type patchFlags struct {
	fs                                                                    *flag.FlagSet
	title, status, stage, due, start, wait, todo, source, reason, log, on string
	progress                                                              int
	waitTask                                                              int64
	noWait, private, public                                               bool
	commits                                                               multiFlag
}

func newPatchFlags(name string) *patchFlags {
	f := &patchFlags{fs: flag.NewFlagSet(name, flag.ContinueOnError)}
	f.fs.SetOutput(io.Discard)
	f.fs.StringVar(&f.title, "title", "", "")
	f.fs.StringVar(&f.status, "status", "", "")
	f.fs.StringVar(&f.stage, "stage", "", "")
	f.fs.IntVar(&f.progress, "progress", 0, "")
	f.fs.StringVar(&f.due, "due", "", "")
	f.fs.StringVar(&f.start, "start", "", "")
	f.fs.Int64Var(&f.waitTask, "wait-task", 0, "")
	f.fs.StringVar(&f.wait, "wait", "", "")
	f.fs.StringVar(&f.todo, "todo", "", "")
	f.fs.BoolVar(&f.noWait, "no-wait", false, "")
	f.fs.StringVar(&f.source, "source", "", "")
	f.fs.BoolVar(&f.private, "private", false, "")
	f.fs.BoolVar(&f.public, "public", false, "")
	f.fs.StringVar(&f.reason, "reason", "", "")
	f.fs.StringVar(&f.log, "log", "", "")
	f.fs.StringVar(&f.on, "on", "", "")
	f.fs.Var(&f.commits, "commit", "")
	return f
}

func (f *patchFlags) parse(args []string) (store.Patch, error) {
	if err := f.fs.Parse(args); err != nil {
		return store.Patch{}, fmt.Errorf("%w\n\n%s", err, usage)
	}
	if f.fs.NArg() > 0 {
		return store.Patch{}, fmt.Errorf("unexpected argument %q (quote multi-word values)", f.fs.Arg(0))
	}
	set := map[string]bool{}
	f.fs.Visit(func(fl *flag.Flag) { set[fl.Name] = true })
	var p store.Patch
	if set["title"] {
		p.Title = &f.title
	}
	if set["status"] {
		st, err := store.ParseStatus(f.status)
		if err != nil {
			return p, err
		}
		p.Status = &st
	}
	if set["stage"] {
		g, err := store.ParseStage(f.stage)
		if err != nil {
			return p, err
		}
		p.Stage = &g
	}
	if set["progress"] {
		p.Progress = &f.progress
	}
	if set["due"] {
		p.Due = &f.due
	}
	if set["start"] {
		p.PlanStart = &f.start
	}
	if set["wait-task"] {
		p.WaitTask = &f.waitTask
	}
	if set["wait"] {
		p.WaitNote = &f.wait
	}
	if f.noWait {
		zero, empty := int64(0), ""
		p.WaitTask, p.WaitNote = &zero, &empty
	}
	if set["todo"] {
		p.Todo = &f.todo
	}
	if set["source"] {
		p.Source = &f.source
	}
	if set["reason"] {
		p.Reason = &f.reason
	}
	if f.private && f.public {
		return p, errors.New("--private and --public conflict")
	}
	if f.private || f.public {
		v := f.private
		p.Private = &v
	}
	p.Commits = f.commits
	p.Log = f.log
	p.On = f.on
	return p, nil
}

func cmdTask(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	e, err := openEnv()
	if err != nil {
		return err
	}
	defer e.close()
	session, _ := e.session()

	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		all := fs.Bool("all", false, "")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		return e.list(os.Stdout, *all)
	case "show":
		id, err := taskID(args[1:])
		if err != nil {
			return err
		}
		return e.show(os.Stdout, id)
	case "add":
		project, err := e.project()
		if err != nil {
			return err
		}
		if e.cfg.Excluded(project) {
			return fmt.Errorf("project %s is excluded from hourensou; nothing recorded", project)
		}
		p, err := newPatchFlags("add").parse(args[1:])
		if err != nil {
			return err
		}
		p.By = store.ByManual
		held := e.holdDone(p.CommitList(project), &p)
		id, err := e.st.AddTask(project, session, p)
		if err != nil {
			return err
		}
		fmt.Printf("added #%d\n", id)
		if held != "" {
			fmt.Println(held)
		}
		return nil
	case "update":
		id, err := taskID(args[1:])
		if err != nil {
			return err
		}
		p, err := newPatchFlags("update").parse(args[2:])
		if err != nil {
			return err
		}
		p.By = store.ByManual
		held := ""
		if t, err := e.st.Task(id); err == nil {
			if held, err = e.holdUpdate(t, &p); err != nil {
				return err
			}
		}
		if err := e.st.UpdateTask(id, session, p); err != nil {
			return err
		}
		fmt.Printf("updated #%d\n", id)
		if held != "" {
			fmt.Println(held)
		}
		return nil
	case "log":
		id, err := taskID(args[1:])
		if err != nil {
			return err
		}
		text := strings.TrimSpace(strings.Join(args[2:], " "))
		if text == "" {
			return errors.New("usage: hourensou task log <id> TEXT")
		}
		if err := e.st.UpdateTask(id, session, store.Patch{Log: text}); err != nil {
			return err
		}
		fmt.Printf("logged #%d\n", id)
		return nil
	}
	return errUsage
}

func taskID(args []string) (int64, error) {
	if len(args) == 0 {
		return 0, errors.New("task id is required")
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(args[0], "#"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid task id %q", args[0])
	}
	return id, nil
}

// list 默认只列当前项目没完成、没取消的任务，用来在新建前查重。
func (e *env) list(w io.Writer, all bool) error {
	project := ""
	if !all {
		var err error
		if project, err = e.project(); err != nil {
			return err
		}
	}
	tasks, err := e.st.Tasks(project)
	if err != nil {
		return err
	}
	n := 0
	for _, t := range tasks {
		if !all && (t.Status == store.Done || t.Status == store.Cancelled) {
			continue
		}
		n++
		st := string(t.Status)
		if t.Stage != store.Dev {
			st += "/" + string(t.Stage)
		}
		line := fmt.Sprintf("#%d [%s %d%%] %s", t.ID, st, t.Progress, t.Title)
		if t.WaitTask != 0 || t.WaitNote != "" {
			line += "  (blocked)"
		}
		if t.Due != "" {
			line += "  due " + t.Due
		}
		if t.Private {
			line += "  (private)"
		}
		if all {
			line += "  project " + e.cfg.Name(t.Project)
		}
		fmt.Fprintln(w, line)
	}
	if n == 0 {
		if all {
			fmt.Fprintln(w, "no tasks")
		} else {
			fmt.Fprintf(w, "no open tasks in project %s\n", e.cfg.Name(project))
		}
	}
	return nil
}

func (e *env) show(w io.Writer, id int64) error {
	t, err := e.st.Task(id)
	if err != nil {
		return err
	}
	date := func(unix int64) string {
		if unix == 0 {
			return "-"
		}
		return time.Unix(unix, 0).Format("2006-01-02 15:04")
	}
	or := func(s string) string {
		if s == "" {
			return "-"
		}
		return s
	}
	fmt.Fprintf(w, "#%d %s\n", t.ID, t.Title)
	fmt.Fprintf(w, "project:   %s (%s)\n", e.cfg.Name(t.Project), t.Project)
	fmt.Fprintf(w, "status:    %s  progress %d%%\n", t.Status, t.Progress)
	if t.Stage != store.Dev {
		fmt.Fprintf(w, "stage:     %s\n", t.Stage)
	}
	if t.WaitTask != 0 {
		fmt.Fprintf(w, "blocked:   waiting on task #%d\n", t.WaitTask)
	}
	if t.WaitNote != "" {
		fmt.Fprintf(w, "blocked:   %s\n", t.WaitNote)
	}
	if t.Todo != "" {
		fmt.Fprintf(w, "todo:      %s\n", t.Todo)
	}
	fmt.Fprintf(w, "start:     planned %s, actual %s\n", or(t.PlanStart), date(t.StartedAt))
	fmt.Fprintf(w, "due:       %s (changed %d times, first %s)\n", or(t.Due), t.DueChanges, or(t.DueFirst))
	fmt.Fprintf(w, "done:      %s\n", date(t.DoneAt))
	fmt.Fprintf(w, "source:    %s\n", or(t.Source))
	fmt.Fprintf(w, "private:   %v\n", t.Private)
	if t.Status == store.Cancelled {
		fmt.Fprintf(w, "cancelled: %s\n", t.CancelReason)
	}
	commits, err := e.st.Commits(id)
	if err != nil {
		return err
	}
	if len(commits) > 0 {
		fmt.Fprintf(w, "commits:   %s\n", strings.Join(commits, " "))
	}
	logs, err := e.st.Logs(id)
	if err != nil {
		return err
	}
	fmt.Fprintln(w, "log:")
	for _, l := range logs {
		var parts []string
		if l.Status != "" {
			parts = append(parts, "status -> "+string(l.Status))
		}
		if l.Due != "" {
			parts = append(parts, "due -> "+l.Due)
		}
		if l.Text != "" {
			parts = append(parts, l.Text)
		}
		fmt.Fprintf(w, "  %s  %s\n", date(l.At), strings.Join(parts, "; "))
	}
	return nil
}
