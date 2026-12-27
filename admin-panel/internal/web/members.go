package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/broadcast"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/members"
)

// membersPage is the search box, its results and the add form.
type membersPage struct {
	Query    string
	Searched bool
	Results  []members.Member
	Capped   bool
	Form     members.Member
	Langs    []string
	Error    string
	Notice   string
}

// Searching is a POST so that names and addresses stay out of URLs and proxy logs.

func (s *Server) membersIndex(w http.ResponseWriter, r *http.Request, _ int64) {
	s.renderMembers(w, http.StatusOK, newMembersPage())
}

func newMembersPage() membersPage {
	return membersPage{Form: members.Member{International: true, Language: "it"}}
}

func (s *Server) renderMembers(w http.ResponseWriter, status int, p membersPage) {
	p.Langs = broadcast.Languages
	s.render(w, status, "members.html", p)
}

// memberError puts an expected failure on the page; anything else is a 500.
func (s *Server) memberError(w http.ResponseWriter, p membersPage, what string, err error) {
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, members.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, members.ErrIDTaken), errors.Is(err, members.ErrEmailTaken):
		status = http.StatusConflict
	case errors.Is(err, members.ErrNoGrant):
		status = http.StatusInternalServerError
		s.Log.Error("failed "+what, "error", err)
	default:
		s.fail(w, what, err)
		return
	}
	p.Error = err.Error()
	s.renderMembers(w, status, p)
}

func (s *Server) membersSearch(w http.ResponseWriter, r *http.Request, _ int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	p := newMembersPage()
	p.Query = strings.TrimSpace(r.PostFormValue("q"))
	found, err := members.Search(r.Context(), s.pool(), p.Query)
	if err != nil {
		s.memberError(w, p, "searching members", err)
		return
	}
	p.Searched = p.Query != ""
	p.Results, p.Capped = found, len(found) == members.SearchLimit
	s.renderMembers(w, http.StatusOK, p)
}

// memberRemoveReview shows who is about to be removed. Nothing changes until its button.
func (s *Server) memberRemoveReview(w http.ResponseWriter, r *http.Request, _ int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	m, err := members.Get(r.Context(), s.pool(), id)
	if err != nil {
		s.memberError(w, newMembersPage(), "reading a member", err)
		return
	}
	s.render(w, http.StatusOK, "member_remove.html", m)
}

func (s *Server) memberRemove(w http.ResponseWriter, r *http.Request, adminID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	queued, err := members.Remove(r.Context(), s.pool(), id)
	if err != nil {
		s.memberError(w, newMembersPage(), "removing a member", err)
		return
	}
	// IDs only: the panel's logs keep no personal data.
	s.Log.Info("member removed", "admin_id", adminID, "telegram_id", id, "groups_queued", queued)
	p := newMembersPage()
	p.Notice = fmt.Sprintf("Member %d removed.", id)
	if queued > 0 {
		p.Notice += fmt.Sprintf(" The bot will take them out of %d group(s) on its next pass (within an hour by default).", queued)
	}
	s.renderMembers(w, http.StatusOK, p)
}

func (s *Server) memberAdd(w http.ResponseWriter, r *http.Request, adminID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	p := newMembersPage()
	// A field that is not a number becomes 0, which Normalise refuses.
	id, _ := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("telegram_id")), 10, 64)
	number, _ := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("member_number")), 10, 64)
	p.Form = members.Member{
		TelegramID:    id,
		MemberNumber:  number,
		Email:         r.PostFormValue("email"),
		FirstName:     r.PostFormValue("first_name"),
		LastName:      r.PostFormValue("last_name"),
		International: r.PostFormValue("international") != "",
		Language:      r.PostFormValue("language"),
	}
	checked := p.Form
	if err := checked.Normalise(); err != nil {
		p.Error = err.Error()
		s.renderMembers(w, http.StatusBadRequest, p)
		return
	}
	if err := members.Add(r.Context(), s.pool(), p.Form); err != nil {
		s.memberError(w, p, "adding a member", err)
		return
	}
	s.Log.Info("member added", "admin_id", adminID, "telegram_id", id, "international", p.Form.International)
	done := newMembersPage()
	done.Notice = fmt.Sprintf("Member %d added. If they already asked to join a group, tell them to send /approva to the bot.", id)
	s.renderMembers(w, http.StatusOK, done)
}
