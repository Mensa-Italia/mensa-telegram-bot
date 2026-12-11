package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/broadcast"
)

// composeForm is what the compose and review pages carry around.
type composeForm struct {
	Texts    broadcast.Texts
	Format   string // "plain" (escaped) or "html"
	Error    string
	Notice   string
	Audience broadcast.Audience
	Langs    []string
	Active   *broadcast.Summary
	History  []broadcast.Summary
}

func (f composeForm) Text(lang string) string { return f.Texts[lang] }

// Message is the text as it will be sent (escaped unless the admin chose HTML).
func (f composeForm) Message(lang string) string {
	t := f.Texts.For(lang)
	if f.Format == "html" {
		return t
	}
	return broadcast.Plain(t)
}

// Fallback reports whether members with this language get the fallback text.
func (f composeForm) Fallback(lang string) bool { return strings.TrimSpace(f.Texts[lang]) == "" }

func readCompose(r *http.Request) composeForm {
	r.ParseForm()
	f := composeForm{Texts: broadcast.Texts{}, Format: r.PostFormValue("format"), Langs: broadcast.Languages}
	if f.Format != "html" {
		f.Format = "plain"
	}
	for _, l := range broadcast.Languages {
		f.Texts[l] = strings.ReplaceAll(r.PostFormValue("text_"+l), "\r\n", "\n")
	}
	return f
}

func (f composeForm) wire() broadcast.Texts {
	out := broadcast.Texts{}
	for _, l := range broadcast.Languages {
		if strings.TrimSpace(f.Texts[l]) == "" {
			continue
		}
		if f.Format == "html" {
			out[l] = f.Texts[l]
		} else {
			out[l] = broadcast.Plain(f.Texts[l])
		}
	}
	return out
}

func (s *Server) broadcastsPage(w http.ResponseWriter, r *http.Request, _ int64) {
	s.renderCompose(w, r, http.StatusOK, composeForm{Texts: broadcast.Texts{}, Format: "plain"})
}

func (s *Server) renderCompose(w http.ResponseWriter, r *http.Request, status int, f composeForm) {
	f.Langs = broadcast.Languages
	var err error
	if f.History, err = broadcast.List(r.Context(), s.pool()); err != nil {
		s.fail(w, "listing broadcasts", err)
		return
	}
	for i := range f.History {
		if f.History[i].Status == broadcast.StatusSending {
			f.Active = &f.History[i]
		}
	}
	s.render(w, status, "broadcasts.html", f)
}

// broadcastTest sends every filled-in language version to the admin who asks.
func (s *Server) broadcastTest(w http.ResponseWriter, r *http.Request, adminID int64) {
	f := readCompose(r)
	if err := f.Texts.Validate(); err != nil {
		f.Error = err.Error()
		s.renderCompose(w, r, http.StatusBadRequest, f)
		return
	}
	if s.Sender == nil {
		f.Error = "Test sends need BOT_TOKEN (DEV_LOG_LINKS mode has no Telegram)."
		s.renderCompose(w, r, http.StatusBadRequest, f)
		return
	}
	wire := f.wire()
	var sent []string
	for _, l := range broadcast.Languages {
		text, ok := wire[l]
		if !ok {
			continue
		}
		if err := s.Sender.Send(r.Context(), adminID, fmt.Sprintf("🧪 <i>Test · %s</i>\n\n%s", strings.ToUpper(l), text)); err != nil {
			f.Error = fmt.Sprintf("The %s test was rejected by Telegram: %v", strings.ToUpper(l), err)
			s.renderCompose(w, r, http.StatusBadRequest, f)
			return
		}
		sent = append(sent, strings.ToUpper(l))
	}
	s.Log.Info("broadcast test sent", "admin_id", adminID, "languages", strings.Join(sent, ","))
	f.Notice = "Test sent to you on Telegram: " + strings.Join(sent, ", ") + "."
	s.renderCompose(w, r, http.StatusOK, f)
}

func (s *Server) broadcastReview(w http.ResponseWriter, r *http.Request, _ int64) {
	f := readCompose(r)
	if err := f.Texts.Validate(); err != nil {
		f.Error = err.Error()
		s.renderCompose(w, r, http.StatusBadRequest, f)
		return
	}
	a, err := broadcast.CountAudience(r.Context(), s.pool())
	if err != nil {
		s.fail(w, "counting the audience", err)
		return
	}
	f.Audience = a
	s.render(w, http.StatusOK, "broadcast_review.html", f)
}

func (s *Server) broadcastStart(w http.ResponseWriter, r *http.Request, adminID int64) {
	f := readCompose(r)
	a, err := broadcast.CountAudience(r.Context(), s.pool())
	if err != nil {
		s.fail(w, "counting the audience", err)
		return
	}
	f.Audience = a
	// The admin types the recipient count: a deliberate act, and a check that the audience
	// did not change under them.
	if strings.TrimSpace(r.PostFormValue("confirm")) != strconv.FormatInt(a.Total, 10) {
		f.Error = fmt.Sprintf("Type %d to confirm.", a.Total)
		s.render(w, http.StatusBadRequest, "broadcast_review.html", f)
		return
	}
	id, err := broadcast.Start(r.Context(), s.pool(), adminID, f.wire())
	if errors.Is(err, broadcast.ErrAlreadySending) {
		f.Error = "Another broadcast is still sending. Wait for it to finish or cancel it."
		s.render(w, http.StatusConflict, "broadcast_review.html", f)
		return
	}
	if err != nil {
		s.fail(w, "starting a broadcast", err)
		return
	}
	s.Log.Info("broadcast started", "admin_id", adminID, "broadcast_id", id, "recipients", a.Total)
	if s.Broadcaster != nil {
		s.Broadcaster.Wake()
	}
	http.Redirect(w, r, fmt.Sprintf("/admin/broadcasts/%d", id), http.StatusSeeOther)
}

func (s *Server) broadcastDetail(w http.ResponseWriter, r *http.Request, _ int64) {
	s.broadcastView(w, r, "broadcast_detail.html")
}

func (s *Server) broadcastFragment(w http.ResponseWriter, r *http.Request, _ int64) {
	s.broadcastView(w, r, "broadcast_progress")
}

func (s *Server) broadcastView(w http.ResponseWriter, r *http.Request, tmpl string) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b, err := broadcast.Get(r.Context(), s.pool(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.fail(w, "reading a broadcast", err)
		return
	}
	s.render(w, http.StatusOK, tmpl, b)
}

func (s *Server) broadcastCancel(w http.ResponseWriter, r *http.Request, adminID int64) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := broadcast.Cancel(r.Context(), s.pool(), id); err != nil {
		s.fail(w, "cancelling a broadcast", err)
		return
	}
	s.Log.Info("broadcast cancelled", "admin_id", adminID, "broadcast_id", id)
	http.Redirect(w, r, fmt.Sprintf("/admin/broadcasts/%d", id), http.StatusSeeOther)
}
