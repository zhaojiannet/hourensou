package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zhaojiannet/hourensou/internal/paths"
	"github.com/zhaojiannet/hourensou/internal/store"
)

func cmdInbox(args []string) error {
	e, err := openEnv()
	if err != nil {
		return err
	}
	defer e.close()
	session, project := e.session()
	if len(args) == 0 {
		if project == "" {
			if project, err = e.project(); err != nil {
				return err
			}
		}
		return e.inbox(os.Stdout, project)
	}
	switch args[0] {
	case "ack":
		if len(args) < 2 {
			return errors.New("usage: hourensou inbox ack <id>...")
		}
		for _, a := range args[1:] {
			id, err := msgID(a)
			if err != nil {
				return err
			}
			if err := e.st.Ack(id, session); err != nil {
				return err
			}
			fmt.Printf("acked #%d\n", id)
		}
		return nil
	case "reply":
		if len(args) < 3 {
			return errors.New("usage: hourensou inbox reply <id> TEXT")
		}
		id, err := msgID(args[1])
		if err != nil {
			return err
		}
		if err := e.st.Reply(id, session, strings.Join(args[2:], " ")); err != nil {
			return err
		}
		fmt.Printf("replied #%d\n", id)
		return nil
	}
	return errUsage
}

func msgID(s string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimPrefix(s, "#"), 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid message id %q", s)
	}
	return id, nil
}

// inbox 列出这个会话该看的未确认留言：属于当前项目的、新需求没选项目的。
func (e *env) inbox(w io.Writer, project string) error {
	msgs, err := e.st.Pending()
	if err != nil {
		return err
	}
	n := 0
	for _, m := range msgs {
		if m.Project != "" && m.Project != project {
			continue
		}
		n++
		fmt.Fprintf(w, "#%d  %s  %s\n", m.ID, time.Unix(m.CreatedAt, 0).Format("2006-01-02 15:04"), e.about(m))
		var extra []string
		if m.Urgency != "" {
			extra = append(extra, "urgency: "+m.Urgency)
		}
		if m.WantBy != "" {
			extra = append(extra, "wanted by: "+m.WantBy)
		}
		if len(extra) > 0 {
			fmt.Fprintf(w, "    %s\n", strings.Join(extra, "  "))
		}
		for _, line := range strings.Split(m.Body, "\n") {
			fmt.Fprintf(w, "    %s\n", line)
		}
		for _, img := range m.Images {
			if img.ClearedAt == 0 {
				fmt.Fprintf(w, "    image: %s\n", filepath.Join(paths.Uploads(e.dataDir), img.File))
			}
		}
	}
	if n == 0 {
		fmt.Fprintln(w, "no unread messages")
	}
	return nil
}

func (e *env) about(m store.Message) string {
	switch {
	case m.TaskID != 0:
		title := "?"
		if t, err := e.st.Task(m.TaskID); err == nil {
			title = t.Title
		}
		return fmt.Sprintf("about task #%d %q (project %s)", m.TaskID, title, e.cfg.Name(m.Project))
	case m.Project != "":
		return fmt.Sprintf("new request for project %s", e.cfg.Name(m.Project))
	}
	return "new request, project not decided"
}
