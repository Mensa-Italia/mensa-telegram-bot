//go:build staging

// STAGING ONLY: the "Mock Mensa" page, which drives the fake Mensa API the staging bot
// verifies members against (expire a member, add one, answer a pending verification...).
//
// This file, the templates in staging/ and the mockapi package are compiled only with
// `-tags staging`. The production image is built without tags (ci.yml), so none of it exists
// in the production binary; staging_off.go is what production compiles instead. CI checks
// that too: it builds the production binary and fails if any of this page's strings are in it.
//
// A staging image deployed to production by mistake refuses to start: registerStaging
// panics unless STAGING=true and MOCK_API_URL are set, and neither exists in the production
// stack.
package web

import (
	"context"
	"embed"
	"html/template"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/mockapi"
)

//go:embed staging/*.html
var stagingTemplates embed.FS

// IsStagingBuild reports whether this binary was built with the staging tag.
const IsStagingBuild = true

func init() {
	// Redefines the empty "staging-nav" block of layout.html: the STAGING badge and the link.
	templates.Funcs(template.FuncMap{
		"modeButton": func(mode, current string) map[string]any {
			return map[string]any{"Mode": mode, "Current": mode == current}
		},
	})
	template.Must(templates.ParseFS(stagingTemplates, "staging/*.html"))
}

func (s *Server) registerStaging(mux *http.ServeMux) {
	if os.Getenv("STAGING") != "true" {
		panic("this admin panel was built for staging (-tags staging) but STAGING=true is not set: refusing to start")
	}
	base := strings.TrimSpace(os.Getenv("MOCK_API_URL"))
	if base == "" {
		panic("staging build: MOCK_API_URL is required (e.g. http://mock-mensa-api:8081)")
	}
	m := &mockPage{s: s, api: &mockapi.Client{BaseURL: base}}
	s.Log.Warn("STAGING build: the Mock Mensa page is enabled", "mock_api", base)

	mux.Handle("GET /admin/mock", s.requireAdmin(m.page))
	mux.Handle("POST /admin/mock/mode", s.requireAdmin(m.setMode))
	mux.Handle("POST /admin/mock/accept-any", s.requireAdmin(m.setAcceptAny))
	mux.Handle("POST /admin/mock/members", s.requireAdmin(m.addMember))
	mux.Handle("POST /admin/mock/members/{number}/active", s.requireAdmin(m.setActive(true)))
	mux.Handle("POST /admin/mock/members/{number}/expired", s.requireAdmin(m.setActive(false)))
	mux.Handle("POST /admin/mock/members/{number}/remove", s.requireAdmin(m.remove))
	mux.Handle("POST /admin/mock/pending/{token}/approve", s.requireAdmin(m.answer(true)))
	mux.Handle("POST /admin/mock/pending/{token}/reject", s.requireAdmin(m.answer(false)))
}

type mockPage struct {
	s   *Server
	api *mockapi.Client
}

type mockView struct {
	State mockapi.State
	Error string
	Now   time.Time
}

func (m *mockPage) ctx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// show renders the page, with errMsg on top if the action before it failed.
func (m *mockPage) show(w http.ResponseWriter, r *http.Request, status int, errMsg string) {
	ctx, cancel := m.ctx(r)
	defer cancel()
	v := mockView{Error: errMsg, Now: m.s.Now()}
	st, err := m.api.State(ctx)
	if err != nil {
		v.Error = strings.TrimSpace(v.Error + " " + err.Error())
		if status == http.StatusOK {
			status = http.StatusBadGateway
		}
	}
	sort.Slice(st.Members, func(i, j int) bool { return st.Members[i].MemberNumber < st.Members[j].MemberNumber })
	sort.Slice(st.Pending, func(i, j int) bool { return st.Pending[i].CreatedAt.Before(st.Pending[j].CreatedAt) })
	v.State = st
	m.s.render(w, status, "mock.html", v)
}

func (m *mockPage) page(w http.ResponseWriter, r *http.Request, _ int64) {
	m.show(w, r, http.StatusOK, "")
}

// done ends an action: back to the page on success (PRG), the page with the error otherwise.
func (m *mockPage) done(w http.ResponseWriter, r *http.Request, adminID int64, what string, err error) {
	if err != nil {
		m.s.Log.Warn("mock action failed", "admin_id", adminID, "action", what, "error", err)
		m.show(w, r, http.StatusBadRequest, what+" failed: "+err.Error())
		return
	}
	m.s.Log.Info("mock action", "admin_id", adminID, "action", what)
	http.Redirect(w, r, "/admin/mock", http.StatusSeeOther)
}

func (m *mockPage) setMode(w http.ResponseWriter, r *http.Request, adminID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	mode := r.PostFormValue("mode")
	ctx, cancel := m.ctx(r)
	defer cancel()
	m.done(w, r, adminID, "set mode "+mode, m.api.SetMode(ctx, mode))
}

func (m *mockPage) setAcceptAny(w http.ResponseWriter, r *http.Request, adminID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	on := r.PostFormValue("on") == "true"
	ctx, cancel := m.ctx(r)
	defer cancel()
	m.done(w, r, adminID, "accept-any "+strconv.FormatBool(on), m.api.SetAcceptAny(ctx, on))
}

func (m *mockPage) addMember(w http.ResponseWriter, r *http.Request, adminID int64) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	n, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("number")), 10, 64)
	if err != nil || n <= 0 {
		m.show(w, r, http.StatusBadRequest, "The membership number must be a positive number.")
		return
	}
	email := strings.TrimSpace(r.PostFormValue("email"))
	if email == "" {
		m.show(w, r, http.StatusBadRequest, "The email is required.")
		return
	}
	mem := mockapi.Member{Email: email, MemberNumber: n, Name: strings.TrimSpace(r.PostFormValue("name")),
		Active: r.PostFormValue("active") == "true"}
	ctx, cancel := m.ctx(r)
	defer cancel()
	m.done(w, r, adminID, "add member "+strconv.FormatInt(n, 10), m.api.AddMember(ctx, mem))
}

func memberNumber(r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue("number"), 10, 64)
	return n, err == nil
}

func (m *mockPage) setActive(active bool) adminHandler {
	return func(w http.ResponseWriter, r *http.Request, adminID int64) {
		n, ok := memberNumber(r)
		if !ok {
			http.NotFound(w, r)
			return
		}
		what := "expire member "
		if active {
			what = "reactivate member "
		}
		ctx, cancel := m.ctx(r)
		defer cancel()
		m.done(w, r, adminID, what+strconv.FormatInt(n, 10), m.api.SetActive(ctx, n, active))
	}
}

func (m *mockPage) remove(w http.ResponseWriter, r *http.Request, adminID int64) {
	n, ok := memberNumber(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := m.ctx(r)
	defer cancel()
	m.done(w, r, adminID, "remove member "+strconv.FormatInt(n, 10), m.api.RemoveMember(ctx, n))
}

func (m *mockPage) answer(approve bool) adminHandler {
	return func(w http.ResponseWriter, r *http.Request, adminID int64) {
		token := r.PathValue("token")
		what := "reject request"
		if approve {
			what = "approve request"
		}
		ctx, cancel := m.ctx(r)
		defer cancel()
		m.done(w, r, adminID, what, m.api.Answer(ctx, token, approve))
	}
}
