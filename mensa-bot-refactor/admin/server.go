package admin

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
)

// cookieName holds the session token. Scoped to /admin, HttpOnly, Secure, SameSite=Strict.
const cookieName = "mensa_admin"

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"duration": formatDuration,
	"ago":      func(t time.Time) string { return formatDuration(now().Sub(t)) },
	"pct":      func(f float64) string { return fmt.Sprintf("%.0f%%", f) },
}).ParseFS(templateFS, "templates/*.html"))

// Handler serves everything under /admin/. Mount it at "/admin/".
func Handler() http.Handler {
	mux := http.NewServeMux()

	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /admin/static/", http.StripPrefix("/admin/static/", http.FileServerFS(static)))

	mux.HandleFunc("GET /admin/login", loginPage)
	mux.HandleFunc("POST /admin/login", loginSubmit)
	mux.HandleFunc("POST /admin/logout", logout)

	mux.Handle("GET /admin/{$}", requireAdmin(dashboard))
	mux.Handle("GET /admin/stats", requireAdmin(statsFragment))

	// Rejects cross-site POSTs (Sec-Fetch-Site / Origin), on top of SameSite=Strict.
	return securityHeaders(http.NewCrossOriginProtection().Handler(mux))
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// The login URL carries a token: never leak it through Referer.
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

type adminHandler func(w http.ResponseWriter, r *http.Request, adminID int64)

func requireAdmin(next adminHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw string
		if c, err := r.Cookie(cookieName); err == nil {
			raw = c.Value
		}
		adminID, err := sessionAdmin(raw)
		if err != nil {
			if !errors.Is(err, errInvalidToken) {
				logger.Error("admin panel: session lookup failed", map[string]interface{}{"error": err.Error()})
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			render(w, http.StatusUnauthorized, "signedout.html", nil)
			return
		}
		next(w, r, adminID)
	})
}

// loginPage does NOT redeem the token. Telegram and some mail/chat clients fetch links to
// build previews; a GET that consumed the token would burn it before the admin clicks.
// The page only shows a button that POSTs it.
func loginPage(w http.ResponseWriter, r *http.Request) {
	render(w, http.StatusOK, "login.html", map[string]string{"Token": r.URL.Query().Get("t")})
}

func loginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	session, adminID, err := redeemLogin(r.PostFormValue("t"))
	if err != nil {
		if !errors.Is(err, errInvalidToken) {
			logger.Error("admin panel: login failed", map[string]interface{}{"error": err.Error()})
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		logger.Warn("admin panel: rejected login token", map[string]interface{}{"remote": r.RemoteAddr})
		render(w, http.StatusUnauthorized, "signedout.html", map[string]bool{"Expired": true})
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    session,
		Path:     "/admin",
		MaxAge:   int(SessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	logger.Info("admin panel: signed in", map[string]interface{}{"admin_id": adminID})
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		revokeSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: "", Path: "/admin", MaxAge: -1,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	render(w, http.StatusOK, "signedout.html", map[string]bool{"LoggedOut": true})
}

func dashboard(w http.ResponseWriter, r *http.Request, adminID int64) {
	s, err := Collect()
	if err != nil {
		logger.Error("admin panel: collecting stats failed", map[string]interface{}{"error": err.Error()})
		http.Error(w, "could not read the database", http.StatusInternalServerError)
		return
	}
	render(w, http.StatusOK, "dashboard.html", s)
}

// statsFragment is the dashboard body alone; panel.js polls it to keep the page live.
func statsFragment(w http.ResponseWriter, r *http.Request, adminID int64) {
	s, err := Collect()
	if err != nil {
		logger.Error("admin panel: collecting stats failed", map[string]interface{}{"error": err.Error()})
		http.Error(w, "could not read the database", http.StatusInternalServerError)
		return
	}
	render(w, http.StatusOK, "stats", s)
}

// render executes into a buffer first, so a template error becomes a clean 500 instead of
// half a page.
func render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		logger.Error("admin panel: template failed", map[string]interface{}{"template": name, "error": err.Error()})
		http.Error(w, "internal error", http.StatusInternalServerError)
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
