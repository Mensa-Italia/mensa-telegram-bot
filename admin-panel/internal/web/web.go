// Package web serves the admin panel under /admin/.
//
// Sign-in, with no passwords and no help from the bot process:
//
//  1. The admin types their Telegram ID on /admin/login.
//  2. If it is in ADMIN_TELEGRAM_IDS, the panel itself DMs them a one-time link (sendMessage
//     with the bot's token). The answer on screen is the same either way, so the form does
//     not reveal who the admins are.
//  3. The link opens a page whose button POSTs the token. A GET never consumes it, because
//     link-preview fetchers would burn it before the admin clicks.
//  4. The token becomes a session cookie. ADMIN_TELEGRAM_IDS is re-checked on every request.
package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/stats"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/store"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/tg"
)

const (
	// LoginTTL is how long a sign-in link stays valid. Short: the link sits in a chat.
	LoginTTL = 10 * time.Minute
	// SessionTTL is how long a session lasts.
	SessionTTL = 12 * time.Hour
	// cookieName holds the session token. Scoped to /admin, HttpOnly, Secure, SameSite=Strict.
	cookieName = "mensa_admin"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"ago":   func(now, t time.Time) string { return formatDuration(now.Sub(t)) },
	"upper": strings.ToUpper,
	"pct1":  func(f float64) string { return fmt.Sprintf("%.1f", f) },
	"pct":   func(f float64) string { return fmt.Sprintf("%.0f%%", f) },
}).ParseFS(templateFS, "templates/*.html"))

// Server is the panel's HTTP surface.
type Server struct {
	Store     *store.Store
	Sender    tg.Sender // nil with DevLogLinks
	Admins    map[int64]bool
	PublicURL string
	// DevLogLinks logs sign-in links instead of DMing them. Local testing only.
	DevLogLinks bool
	// Logs is where the bot's logs come from. Nil: the Logs page says it is not configured.
	Logs LogSource
	// Broadcaster is woken when a broadcast starts. Optional.
	Broadcaster interface{ Wake() }
	Log         *slog.Logger
	Now         func() time.Time

	limiter *limiter
}

// Handler returns the routes. /health is for the container healthcheck; Traefik only
// forwards /admin to this service.
func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	s.limiter = newLimiter(s.Now)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /admin/static/", http.StripPrefix("/admin/static/", http.FileServerFS(static)))
	mux.Handle("GET /admin", http.RedirectHandler("/admin/", http.StatusMovedPermanently))

	mux.HandleFunc("GET /admin/login", s.loginForm)
	mux.HandleFunc("POST /admin/login", s.loginRequest)
	mux.HandleFunc("GET /admin/login/confirm", s.confirmPage)
	mux.HandleFunc("POST /admin/login/confirm", s.confirmSubmit)
	mux.HandleFunc("POST /admin/logout", s.logout)

	mux.Handle("GET /admin/{$}", s.requireAdmin(s.dashboard))
	mux.Handle("GET /admin/stats", s.requireAdmin(s.statsFragment))

	mux.Handle("GET /admin/members", s.requireAdmin(s.membersIndex))
	mux.Handle("POST /admin/members", s.requireAdmin(s.memberAdd))
	mux.Handle("POST /admin/members/search", s.requireAdmin(s.membersSearch))
	mux.Handle("POST /admin/members/remove/review", s.requireAdmin(s.memberRemoveReview))
	mux.Handle("POST /admin/members/remove", s.requireAdmin(s.memberRemove))

	mux.Handle("GET /admin/trends", s.requireAdmin(s.trendsPage))
	mux.Handle("GET /admin/logs", s.requireAdmin(s.logsPage))
	mux.Handle("GET /admin/logs/stream", s.requireAdmin(s.logsStream))
	mux.Handle("GET /admin/broadcasts", s.requireAdmin(s.broadcastsPage))
	mux.Handle("POST /admin/broadcasts/test", s.requireAdmin(s.broadcastTest))
	mux.Handle("POST /admin/broadcasts/review", s.requireAdmin(s.broadcastReview))
	mux.Handle("POST /admin/broadcasts", s.requireAdmin(s.broadcastStart))
	mux.Handle("GET /admin/broadcasts/{id}", s.requireAdmin(s.broadcastDetail))
	mux.Handle("GET /admin/broadcasts/{id}/progress", s.requireAdmin(s.broadcastFragment))
	mux.Handle("POST /admin/broadcasts/{id}/cancel", s.requireAdmin(s.broadcastCancel))
	// Staging builds only (-tags staging): the Mock Mensa page. A no-op in production.
	s.registerStaging(mux)

	// Rejects cross-site POSTs (Sec-Fetch-Site / Origin), on top of SameSite=Strict.
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// The confirm URL carries a token: never leak it through Referer.
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------------------
// Sign-in
// ---------------------------------------------------------------------------

func (s *Server) loginForm(w http.ResponseWriter, r *http.Request) {
	s.render(w, http.StatusOK, "login.html", nil)
}

func (s *Server) loginRequest(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	id, err := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("id")), 10, 64)
	if err != nil {
		s.render(w, http.StatusBadRequest, "login.html", map[string]string{"Error": "That is not a Telegram ID: it is a number, like 123456789."})
		return
	}
	if !s.limiter.allow(id) {
		s.render(w, http.StatusTooManyRequests, "login.html", map[string]string{"Error": "Too many requests. Wait a minute and try again."})
		return
	}
	if s.Admins[id] {
		if err := s.sendLink(r.Context(), id); err != nil {
			s.Log.Error("sign-in link not delivered", "admin_id", id, "error", err)
		}
	} else {
		s.Log.Warn("sign-in requested for a non-admin id", "id", id, "remote", r.RemoteAddr)
	}
	// Same answer whether or not the ID is an admin's.
	s.render(w, http.StatusOK, "sent.html", nil)
}

func (s *Server) sendLink(ctx context.Context, adminID int64) error {
	_ = s.Store.PurgeExpired(ctx, s.Now())
	raw, err := s.newToken(ctx, store.KindLogin, adminID, LoginTTL)
	if err != nil {
		return err
	}
	link := s.PublicURL + "/login/confirm?t=" + url.QueryEscape(raw)
	if s.DevLogLinks {
		s.Log.Warn("DEV_LOG_LINKS: sign-in link (never enable this in production)", "admin_id", adminID, "link", link)
		return nil
	}
	text := fmt.Sprintf("🔐 <a href=\"%s\">Open the admin panel</a>\n\nThe link works once and expires in %d minutes. Do not forward it. If you did not ask for it, ignore this message.",
		template.HTMLEscapeString(link), int(LoginTTL.Minutes()))
	if err := s.Sender.Send(ctx, adminID, text); err != nil {
		return err
	}
	s.Log.Info("sign-in link sent", "admin_id", adminID)
	return nil
}

// confirmPage does NOT consume the token: see the package comment.
func (s *Server) confirmPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, http.StatusOK, "confirm.html", map[string]string{"Token": r.URL.Query().Get("t")})
}

func (s *Server) confirmSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	raw := r.PostFormValue("t")
	adminID, err := s.Store.TakeToken(r.Context(), hashToken(raw), store.KindLogin, s.Now())
	if err == nil && !s.Admins[adminID] {
		err = store.ErrNoToken // removed from the admins since the link was sent
	}
	if err != nil {
		if !errors.Is(err, store.ErrNoToken) {
			s.fail(w, "redeeming a sign-in link", err)
			return
		}
		s.Log.Warn("rejected sign-in link", "remote", r.RemoteAddr)
		s.render(w, http.StatusUnauthorized, "login.html", map[string]string{"Error": "That link has expired or has already been used. Ask for a new one."})
		return
	}
	session, err := s.newToken(r.Context(), store.KindSession, adminID, SessionTTL)
	if err != nil {
		s.fail(w, "opening a session", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: session, Path: "/admin", MaxAge: int(SessionTTL.Seconds()),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	s.Log.Info("signed in", "admin_id", adminID)
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		_ = s.Store.DeleteToken(r.Context(), hashToken(c.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/admin", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
}

type adminHandler func(w http.ResponseWriter, r *http.Request, adminID int64)

func (s *Server) requireAdmin(next adminHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var adminID int64
		err := store.ErrNoToken
		if c, cerr := r.Cookie(cookieName); cerr == nil && c.Value != "" {
			adminID, err = s.Store.TokenAdmin(r.Context(), hashToken(c.Value), store.KindSession, s.Now())
		}
		if err == nil && !s.Admins[adminID] {
			err = store.ErrNoToken
		}
		if err != nil {
			if !errors.Is(err, store.ErrNoToken) {
				s.fail(w, "checking a session", err)
				return
			}
			if r.Header.Get("X-Requested-With") == "panel" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/admin/login", http.StatusSeeOther)
			return
		}
		next(w, r, adminID)
	})
}

func (s *Server) newToken(ctx context.Context, kind string, adminID int64, ttl time.Duration) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	raw := base64.RawURLEncoding.EncodeToString(b)
	// Only the hash is stored: a database dump hands out no live links or sessions.
	return raw, s.Store.PutToken(ctx, hashToken(raw), kind, adminID, s.Now().Add(ttl))
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ---------------------------------------------------------------------------
// Dashboard
// ---------------------------------------------------------------------------

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, _ int64) {
	st, err := stats.Collect(r.Context(), s.pool(), s.Now())
	if err != nil {
		s.fail(w, "collecting stats", err)
		return
	}
	s.render(w, http.StatusOK, "dashboard.html", st)
}

// statsFragment is the dashboard body alone; panel.js polls it to keep the page live.
func (s *Server) statsFragment(w http.ResponseWriter, r *http.Request, _ int64) {
	st, err := stats.Collect(r.Context(), s.pool(), s.Now())
	if err != nil {
		s.fail(w, "collecting stats", err)
		return
	}
	s.render(w, http.StatusOK, "stats", st)
}

func (s *Server) pool() *pgxpool.Pool { return s.Store.Pool }

// ---------------------------------------------------------------------------

func (s *Server) fail(w http.ResponseWriter, what string, err error) {
	s.Log.Error("failed "+what, "error", err)
	http.Error(w, "Something went wrong. The details are in the panel's logs.", http.StatusInternalServerError)
}

// render executes into a buffer first, so a template error is a clean 500, not half a page.
func (s *Server) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		s.fail(w, "rendering "+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func formatDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}
