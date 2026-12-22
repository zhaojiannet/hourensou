package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/zhaojiannet/hourensou/internal/store"
)

// editableMsg 取要改、删的反馈：从局域网打开只能动还没有会话收到的，本机都能动。
func (s *Server) editableMsg(w http.ResponseWriter, r *http.Request, l *Lang) (store.Message, bool) {
	id, ok := parseID(r.PathValue("id"))
	m, err := s.st.Message(id)
	if !ok || err != nil || (!s.isLocal(r) && m.DeliveredAt != 0) {
		s.notFound(w, r, l)
		return m, false
	}
	return m, true
}

func (s *Server) msgURL(l *Lang, q string) string { return l.Base() + "/message?" + q }

func (s *Server) messageEdit(w http.ResponseWriter, r *http.Request, l *Lang) {
	m, ok := s.editableMsg(w, r, l)
	if !ok {
		return
	}
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	f := msgForm{About: "new", Body: m.Body, Due: m.WantBy, Urgency: m.Urgency}
	if m.TaskID != 0 {
		f.About = strconv.FormatInt(m.TaskID, 10)
	} else if m.Project != "" {
		f.Project = sn.name(m.Project)
	}
	s.renderMsgEdit(w, r, l, sn, m, f, nil, http.StatusOK)
}

func (s *Server) renderMsgEdit(w http.ResponseWriter, r *http.Request, l *Lang, sn *snapshot, m store.Message, f msgForm, errs []string, status int) {
	p, err := s.messagePage(sn, l, f, false, m.TaskID)
	if err != nil {
		s.fail(w, err)
		return
	}
	p.EditID, p.Errors = m.ID, errs
	for _, n := range liveImages(m.Images) {
		p.Images = append(p.Images, editImg{n, slices.Contains(f.Drop, n)})
	}
	s.render(w, r, l, status, "message", l.T("msg_edit"), "message", p)
}

func (s *Server) messageUpdate(w http.ResponseWriter, r *http.Request, l *Lang) {
	if !readForm(w, r, msgPostLimit) {
		return
	}
	defer dropForm(r)
	old, ok := s.editableMsg(w, r, l)
	if !ok {
		return
	}
	sn, ok := s.snap(w, l)
	if !ok {
		return
	}
	f := postedMsg(r)
	m, errs := s.validate(sn, l, f, old.TaskID)
	kept := liveImages(old.Images)
	var ups []upload
	if !sn.cfg.NoImages {
		kept = slices.DeleteFunc(kept, func(n string) bool { return slices.Contains(f.Drop, n) })
		var imgErrs []string
		ups, imgErrs = readImages(r, l, maxImages-len(kept), kept)
		errs = append(errs, imgErrs...)
	}
	if len(errs) == 0 {
		if err := s.writeImages(ups); err != nil {
			s.fail(w, err)
			return
		}
		m.ID = old.ID
		for _, n := range kept {
			m.Images = append(m.Images, store.Image{File: n})
		}
		m.Images = append(m.Images, uploadNames(ups)...)
		err := s.st.UpdateMessage(m, !s.isLocal(r))
		switch {
		case errors.Is(err, store.ErrNotified):
			// 打开编辑页后、保存前有会话收到了
			errs = append(errs, l.T("msg_locked"))
		case err != nil:
			s.fail(w, err)
			return
		default:
			s.sweepImages()
			http.Redirect(w, r, s.msgURL(l, "saved=1"), http.StatusSeeOther)
			return
		}
	}
	s.renderMsgEdit(w, r, l, sn, old, f, errs, http.StatusUnprocessableEntity)
}

func (s *Server) messageDelete(w http.ResponseWriter, r *http.Request, l *Lang) {
	if !readPost(w, r) {
		return
	}
	m, ok := s.editableMsg(w, r, l)
	if !ok {
		return
	}
	err := s.st.DeleteMessage(m.ID, !s.isLocal(r))
	switch {
	case errors.Is(err, store.ErrNotified):
		http.Redirect(w, r, s.msgURL(l, "locked=1"), http.StatusSeeOther)
	case err != nil:
		s.fail(w, err)
	default:
		s.sweepImages()
		http.Redirect(w, r, s.msgURL(l, "deleted=1"), http.StatusSeeOther)
	}
}
