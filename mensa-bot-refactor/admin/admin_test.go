package admin

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/internal/testdb"
)

var dbReady bool

func TestMain(m *testing.M) {
	terminate := func() {}
	dsn, stop, err := testdb.Start(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "admin: no postgres (is Docker running?), DB tests will skip: %v\n", err)
	} else {
		terminate = stop
		os.Setenv("DATABASE_URL", dsn)
		if err := database.Init(); err != nil {
			terminate()
			panic("database.Init failed: " + err.Error())
		}
		dbReady = true
	}
	code := m.Run()
	if dbReady {
		_ = database.Close()
	}
	terminate()
	os.Exit(code)
}

const adminID int64 = 700001

func setup(t *testing.T) {
	t.Helper()
	if !dbReady {
		t.Skip("no postgres available")
	}
	for _, table := range []string{
		"admin_tokens", "pending_removals", "groups_associations", "pending_join_requests", "user_preferences", "users", "groups",
	} {
		if err := database.Get().Exec("DELETE FROM " + table).Error; err != nil {
			t.Fatalf("clear %s: %v", table, err)
		}
	}
	now = time.Now
	t.Cleanup(func() { now = time.Now })
	addUser(t, adminID, true, false, "it")
}

func addUser(t *testing.T, id int64, botAdmin, international bool, lang string) {
	t.Helper()
	u := &database.User{
		TelegramID: id, MensaEmail: fmt.Sprintf("u%d@mensa.it", id), FirstName: "A", LastName: "B",
		MemberNumber: id, IsBotAdmin: botAdmin, IsInternational: international, Language: lang,
	}
	if err := database.Get().Create(u).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
}

func do(t *testing.T, method, target string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, req)
	return rec
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName && c.Value != "" {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/admin" {
				t.Fatalf("session cookie is not locked down: %+v", c)
			}
			return c
		}
	}
	t.Fatalf("no session cookie set (status %d)", rec.Code)
	return nil
}

func signIn(t *testing.T) *http.Cookie {
	t.Helper()
	token, err := IssueLoginToken(adminID)
	if err != nil {
		t.Fatal(err)
	}
	rec := do(t, "POST", "/admin/login", url.Values{"t": {token}}, nil)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("login: status %d", rec.Code)
	}
	return sessionCookie(t, rec)
}

func TestLoginFlow(t *testing.T) {
	setup(t)
	token, err := IssueLoginToken(adminID)
	if err != nil {
		t.Fatal(err)
	}

	// The GET page must not consume the token: link previews fetch it.
	for i := 0; i < 2; i++ {
		rec := do(t, "GET", "/admin/login?t="+url.QueryEscape(token), nil, nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="`+token+`"`) {
			t.Fatalf("login page: %d %s", rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("login page must not leak the token through Referer")
		}
	}

	rec := do(t, "POST", "/admin/login", url.Values{"t": {token}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/" {
		t.Fatalf("login: %d %v", rec.Code, rec.Header())
	}
	cookie := sessionCookie(t, rec)

	if rec := do(t, "GET", "/admin/", nil, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Active members") {
		t.Fatalf("dashboard: %d", rec.Code)
	}
	if rec := do(t, "GET", "/admin/stats", nil, cookie); rec.Code != 200 || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("stats fragment: %d", rec.Code)
	}

	// Single use.
	if rec := do(t, "POST", "/admin/login", url.Values{"t": {token}}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("reused token: status %d", rec.Code)
	}

	do(t, "POST", "/admin/logout", url.Values{}, cookie)
	if rec := do(t, "GET", "/admin/", nil, cookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("after logout: status %d", rec.Code)
	}
}

func TestDashboardNeedsASession(t *testing.T) {
	setup(t)
	for _, c := range []*http.Cookie{nil, {Name: cookieName, Value: "forged"}} {
		if rec := do(t, "GET", "/admin/", nil, c); rec.Code != http.StatusUnauthorized {
			t.Fatalf("cookie %v: status %d", c, rec.Code)
		}
	}
}

func TestExpiredLoginTokenIsRejected(t *testing.T) {
	setup(t)
	token, _ := IssueLoginToken(adminID)
	now = func() time.Time { return time.Now().Add(LoginTTL + time.Second) }
	if rec := do(t, "POST", "/admin/login", url.Values{"t": {token}}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired token: status %d", rec.Code)
	}
}

func TestExpiredSessionIsRejected(t *testing.T) {
	setup(t)
	cookie := signIn(t)
	now = func() time.Time { return time.Now().Add(SessionTTL + time.Second) }
	if rec := do(t, "GET", "/admin/", nil, cookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired session: status %d", rec.Code)
	}
}

func TestDemotedAdminLosesAccessAtOnce(t *testing.T) {
	setup(t)
	cookie := signIn(t)
	database.Get().Model(&database.User{}).Where("telegram_id = ?", adminID).Update("is_bot_admin", false)
	if rec := do(t, "GET", "/admin/", nil, cookie); rec.Code != http.StatusUnauthorized {
		t.Fatalf("demoted admin: status %d", rec.Code)
	}
}

func TestLoginTokenIsNotASession(t *testing.T) {
	setup(t)
	token, _ := IssueLoginToken(adminID)
	if rec := do(t, "GET", "/admin/", nil, &http.Cookie{Name: cookieName, Value: token}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("login token used as a session: status %d", rec.Code)
	}
}

func TestCrossSitePostIsRejected(t *testing.T) {
	setup(t)
	token, _ := IssueLoginToken(adminID)
	req := httptest.NewRequest("POST", "/admin/login", strings.NewReader(url.Values{"t": {token}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site POST: status %d", rec.Code)
	}
}

func TestOnlyHashesAreStored(t *testing.T) {
	setup(t)
	token, _ := IssueLoginToken(adminID)
	var n int64
	database.Get().Model(&database.AdminToken{}).Where("hash = ?", token).Count(&n)
	if n != 0 {
		t.Fatal("the raw token must never be stored")
	}
}

func TestCollect(t *testing.T) {
	setup(t)
	addUser(t, 2, false, true, "en")
	addUser(t, 3, false, false, "")
	addUser(t, 4, false, false, "de")
	database.Get().Create(&database.Group{GroupID: -100, Title: "Roma", Status: database.GroupStatusAdmin})
	database.Get().Create(&database.Group{GroupID: -200, Title: "Old", Status: database.GroupStatusLeft})
	database.Get().Create(&database.GroupAssociation{UserID: 2, GroupID: -100})
	database.Get().Create(&database.GroupAssociation{UserID: 3, GroupID: -100})
	synced := time.Now()
	database.Get().Model(&database.User{}).Where("telegram_id IN ?", []int64{2, 4}).Update("groups_synced_at", synced)
	database.Get().Create(&database.PendingJoinRequest{UserID: 9, GroupID: -100})
	database.Get().Create(&database.PendingJoinRequest{UserID: 9, GroupID: -200, RemindedAt: &synced})
	database.Get().Create(&database.PendingRemoval{UserID: 8, GroupID: -100, Attempts: 2})

	s, err := Collect()
	if err != nil {
		t.Fatal(err)
	}
	if s.Members != 4 || s.International != 1 || s.Italian != 3 || s.BotAdmins != 1 {
		t.Fatalf("member counts: %+v", s)
	}
	if s.Unsynced != 2 || s.InNoGroup != 1 {
		t.Fatalf("sync counts: unsynced %d, in no group %d", s.Unsynced, s.InNoGroup)
	}
	if len(s.Languages) != 3 || s.Languages[0].Language != "it" || s.Languages[0].N != 2 || s.Languages[0].Percent != 50 {
		t.Fatalf("languages: %+v", s.Languages)
	}
	if s.ActiveGroups != 1 || s.LeftGroups != 1 || s.Groups[0].Title != "Roma" || s.Groups[0].Members != 2 {
		t.Fatalf("groups: %+v", s.Groups)
	}
	if s.PendingJoins != 2 || s.PendingUsers != 1 || s.PendingRemind != 1 || s.OldestPending == nil {
		t.Fatalf("pending joins: %+v", s)
	}
	if s.Removals != 1 || s.RemovalsFailed != 1 {
		t.Fatalf("removals: %+v", s)
	}
}

func TestPanelURL(t *testing.T) {
	t.Setenv("ADMIN_PANEL_URL", "")
	t.Setenv("CALLME_BASE_URL", "https://telegrambot.svc.mensa.it/callme_api/")
	if got := PanelURL(); got != "https://telegrambot.svc.mensa.it/admin" {
		t.Fatalf("derived: %q", got)
	}
	t.Setenv("ADMIN_PANEL_URL", "https://panel.example/admin/")
	if got := PanelURL(); got != "https://panel.example/admin" {
		t.Fatalf("explicit: %q", got)
	}
	t.Setenv("ADMIN_PANEL_URL", "")
	t.Setenv("CALLME_BASE_URL", "")
	if got := PanelURL(); got != "" {
		t.Fatalf("unset: %q", got)
	}
}
