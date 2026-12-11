package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/botlogs"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/store"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/testpg"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/trends"
)

var trendsDay = trends.Day

var st *store.Store

func TestMain(m *testing.M) {
	dsn, stop, err := testpg.Start(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "web: no postgres (is Docker running?), DB tests will skip: %v\n", err)
		os.Exit(m.Run())
	}
	st, err = store.Open(context.Background(), dsn)
	if err != nil {
		panic(err)
	}
	code := m.Run()
	st.Close()
	stop()
	os.Exit(code)
}

const adminID int64 = 700001

type fakeSender struct {
	mu   sync.Mutex
	sent map[int64][]string
}

func (f *fakeSender) Send(_ context.Context, chatID int64, html string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent[chatID] = append(f.sent[chatID], html)
	return nil
}

type env struct {
	t      *testing.T
	srv    *Server
	h      http.Handler
	sender *fakeSender
	clock  time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	if st == nil {
		t.Skip("no postgres available")
	}
	if _, err := st.Pool.Exec(context.Background(), `TRUNCATE admin_panel.tokens`); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, sender: &fakeSender{sent: map[int64][]string{}}, clock: time.Now()}
	e.srv = &Server{
		Store: st, Sender: e.sender, Admins: map[int64]bool{adminID: true},
		PublicURL: "https://bot.example/admin", Now: func() time.Time { return e.clock },
	}
	e.h = e.srv.Handler()
	return e
}

func (e *env) do(method, target string, form url.Values, cookie *http.Cookie, hdr ...string) *httptest.ResponseRecorder {
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

var linkRE = regexp.MustCompile(`href="https://bot\.example/admin/login/confirm\?t=([^"]+)"`)

// requestLink asks for a sign-in link and returns the token from the DM.
func (e *env) requestLink(id int64) string {
	e.t.Helper()
	before := len(e.sender.sent[id])
	if rec := e.do("POST", "/admin/login", url.Values{"id": {fmt.Sprint(id)}}, nil); rec.Code != 200 {
		e.t.Fatalf("request link: %d", rec.Code)
	}
	if len(e.sender.sent[id]) != before+1 {
		e.t.Fatalf("no DM sent to %d", id)
	}
	m := linkRE.FindStringSubmatch(e.sender.sent[id][before])
	if m == nil {
		e.t.Fatalf("no link in DM: %s", e.sender.sent[id][before])
	}
	tok, _ := url.QueryUnescape(m[1])
	return tok
}

func (e *env) session(rec *httptest.ResponseRecorder) *http.Cookie {
	e.t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == cookieName && c.Value != "" {
			if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/admin" {
				e.t.Fatalf("session cookie not locked down: %+v", c)
			}
			return c
		}
	}
	e.t.Fatalf("no session cookie (status %d)", rec.Code)
	return nil
}

func (e *env) signIn() *http.Cookie {
	e.t.Helper()
	rec := e.do("POST", "/admin/login/confirm", url.Values{"t": {e.requestLink(adminID)}}, nil)
	return e.session(rec)
}

func TestSignInFlow(t *testing.T) {
	e := newEnv(t)
	tok := e.requestLink(adminID)

	// GET never consumes the token (link previews).
	for i := 0; i < 2; i++ {
		rec := e.do("GET", "/admin/login/confirm?t="+url.QueryEscape(tok), nil, nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="`+tok+`"`) {
			t.Fatalf("confirm page: %d", rec.Code)
		}
		if rec.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Fatal("confirm page must not leak the token through Referer")
		}
	}

	rec := e.do("POST", "/admin/login/confirm", url.Values{"t": {tok}}, nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/" {
		t.Fatalf("confirm: %d %v", rec.Code, rec.Header())
	}
	cookie := e.session(rec)

	if rec := e.do("GET", "/admin/", nil, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Active members") {
		t.Fatalf("dashboard: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("GET", "/admin/stats", nil, cookie); rec.Code != 200 || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("fragment: %d", rec.Code)
	}

	if rec := e.do("POST", "/admin/login/confirm", url.Values{"t": {tok}}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("reused link: %d", rec.Code)
	}

	e.do("POST", "/admin/logout", url.Values{}, cookie)
	if rec := e.do("GET", "/admin/", nil, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("after logout: %d", rec.Code)
	}
}

func TestNonAdminGetsNoDMAndTheSameAnswer(t *testing.T) {
	e := newEnv(t)
	admin := e.do("POST", "/admin/login", url.Values{"id": {fmt.Sprint(adminID)}}, nil)
	other := e.do("POST", "/admin/login", url.Values{"id": {"424242"}}, nil)
	if other.Code != admin.Code || other.Body.String() != admin.Body.String() {
		t.Fatal("the answer must not reveal whether an ID is an admin's")
	}
	if len(e.sender.sent[424242]) != 0 {
		t.Fatal("a non-admin must get no DM")
	}
}

func TestSignInIsRateLimited(t *testing.T) {
	e := newEnv(t)
	e.requestLink(adminID)
	if rec := e.do("POST", "/admin/login", url.Values{"id": {fmt.Sprint(adminID)}}, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("second request within a minute: %d", rec.Code)
	}
	e.clock = e.clock.Add(perIDCooldown)
	e.requestLink(adminID)

	for i := 0; i < globalPerMinute; i++ {
		e.do("POST", "/admin/login", url.Values{"id": {fmt.Sprint(1000 + i)}}, nil)
	}
	if rec := e.do("POST", "/admin/login", url.Values{"id": {"5555"}}, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("global limit: %d", rec.Code)
	}
}

func TestUnauthenticated(t *testing.T) {
	e := newEnv(t)
	for _, c := range []*http.Cookie{nil, {Name: cookieName, Value: "forged"}} {
		if rec := e.do("GET", "/admin/", nil, c); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/login" {
			t.Fatalf("cookie %v: %d", c, rec.Code)
		}
	}
	if rec := e.do("GET", "/admin/stats", nil, nil, "X-Requested-With", "panel"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("polling without a session: %d", rec.Code)
	}
}

func TestExpiry(t *testing.T) {
	e := newEnv(t)
	tok := e.requestLink(adminID)
	e.clock = e.clock.Add(LoginTTL + time.Second)
	if rec := e.do("POST", "/admin/login/confirm", url.Values{"t": {tok}}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expired link: %d", rec.Code)
	}

	e = newEnv(t)
	cookie := e.signIn()
	e.clock = e.clock.Add(SessionTTL + time.Second)
	if rec := e.do("GET", "/admin/", nil, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("expired session: %d", rec.Code)
	}
}

func TestRemovedAdminLosesAccessAtOnce(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	delete(e.srv.Admins, adminID)
	if rec := e.do("GET", "/admin/", nil, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("removed admin, open session: %d", rec.Code)
	}

	e = newEnv(t)
	tok := e.requestLink(adminID)
	delete(e.srv.Admins, adminID)
	if rec := e.do("POST", "/admin/login/confirm", url.Values{"t": {tok}}, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("removed admin, pending link: %d", rec.Code)
	}
}

func TestLoginTokenIsNotASession(t *testing.T) {
	e := newEnv(t)
	tok := e.requestLink(adminID)
	if rec := e.do("GET", "/admin/", nil, &http.Cookie{Name: cookieName, Value: tok}); rec.Code != http.StatusSeeOther {
		t.Fatalf("login token as session: %d", rec.Code)
	}
}

func TestCrossSitePostIsRejected(t *testing.T) {
	e := newEnv(t)
	rec := e.do("POST", "/admin/login", url.Values{"id": {fmt.Sprint(adminID)}}, nil, "Sec-Fetch-Site", "cross-site")
	if rec.Code != http.StatusForbidden || len(e.sender.sent[adminID]) != 0 {
		t.Fatalf("cross-site POST: %d", rec.Code)
	}
}

func TestOnlyHashesAreStored(t *testing.T) {
	e := newEnv(t)
	tok := e.requestLink(adminID)
	var n int
	st.Pool.QueryRow(context.Background(), `SELECT count(*) FROM admin_panel.tokens WHERE hash = $1`, tok).Scan(&n)
	if n != 0 {
		t.Fatal("raw token stored")
	}
}

func TestBadID(t *testing.T) {
	e := newEnv(t)
	if rec := e.do("POST", "/admin/login", url.Values{"id": {"@someone"}}, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("non-numeric id: %d", rec.Code)
	}
}

func TestHealthAndStatic(t *testing.T) {
	e := newEnv(t)
	for target, want := range map[string]int{"/health": 200, "/admin/static/panel.css": 200, "/admin": 301, "/admin/login": 200} {
		if rec := e.do("GET", target, nil, nil); rec.Code != want {
			t.Errorf("GET %s: %d, want %d", target, rec.Code, want)
		}
	}
}

func seedMembers(t *testing.T, n int) {
	t.Helper()
	ctx := context.Background()
	st.Pool.Exec(ctx, `TRUNCATE admin_panel.broadcasts CASCADE`)
	st.Pool.Exec(ctx, `TRUNCATE public.users CASCADE`)
	for i := 1; i <= n; i++ {
		if _, err := st.Pool.Exec(ctx, `INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number, language)
			VALUES ($1, $2, 'A', 'B', $1, 'it')`, 500+i, fmt.Sprintf("m%d@mensa.it", i)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBroadcastFlow(t *testing.T) {
	e := newEnv(t)
	seedMembers(t, 3)
	cookie := e.signIn()
	form := url.Values{"text_it": {"Ciao <3"}, "text_en": {""}, "format": {"plain"}}

	// Test send goes to the admin only, escaped.
	if rec := e.do("POST", "/admin/broadcasts/test", form, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Test sent") {
		t.Fatalf("test send: %d %s", rec.Code, rec.Body.String())
	}
	last := e.sender.sent[adminID][len(e.sender.sent[adminID])-1]
	if !strings.Contains(last, "Ciao &lt;3") || strings.Contains(last, "&amp;lt;") {
		t.Fatalf("test message not escaped: %q", last)
	}
	for i := 501; i <= 503; i++ {
		if len(e.sender.sent[int64(i)]) != 0 {
			t.Fatal("a test send reached a member")
		}
	}

	// Review shows the audience.
	if rec := e.do("POST", "/admin/broadcasts/review", form, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Send to 3 members") {
		t.Fatalf("review: %d", rec.Code)
	}

	// Wrong confirmation number: nothing starts.
	bad := url.Values{"text_it": {"Ciao <3"}, "format": {"plain"}, "confirm": {"2"}}
	if rec := e.do("POST", "/admin/broadcasts", bad, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong confirm: %d", rec.Code)
	}
	var n int
	st.Pool.QueryRow(context.Background(), `SELECT count(*) FROM admin_panel.broadcasts`).Scan(&n)
	if n != 0 {
		t.Fatal("a broadcast started without the right confirmation")
	}

	good := url.Values{"text_it": {"Ciao <3"}, "format": {"plain"}, "confirm": {"3"}}
	rec := e.do("POST", "/admin/broadcasts", good, cookie)
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/admin/broadcasts/") {
		t.Fatalf("start: %d %v", rec.Code, rec.Header())
	}
	loc := rec.Header().Get("Location")
	if rec := e.do("GET", loc, nil, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "sending") {
		t.Fatalf("detail: %d", rec.Code)
	}
	if rec := e.do("GET", loc+"/progress", nil, cookie); rec.Code != 200 || strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("progress fragment: %d", rec.Code)
	}

	// A second one is refused while the first is sending.
	if rec := e.do("POST", "/admin/broadcasts", good, cookie); rec.Code != http.StatusConflict {
		t.Fatalf("second broadcast: %d", rec.Code)
	}

	if rec := e.do("POST", loc+"/cancel", url.Values{}, cookie); rec.Code != http.StatusSeeOther {
		t.Fatalf("cancel: %d", rec.Code)
	}
	if rec := e.do("GET", "/admin/broadcasts", nil, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "cancelled") {
		t.Fatalf("history: %d", rec.Code)
	}
}

func TestBroadcastNeedsItalian(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	if rec := e.do("POST", "/admin/broadcasts/review", url.Values{"text_en": {"Hi"}}, cookie); rec.Code != http.StatusBadRequest {
		t.Fatalf("review without IT: %d", rec.Code)
	}
}

func TestBroadcastPagesNeedASession(t *testing.T) {
	e := newEnv(t)
	for _, p := range []string{"/admin/broadcasts", "/admin/broadcasts/1"} {
		if rec := e.do("GET", p, nil, nil); rec.Code != http.StatusSeeOther {
			t.Errorf("GET %s: %d", p, rec.Code)
		}
	}
	if rec := e.do("POST", "/admin/broadcasts", url.Values{"text_it": {"x"}, "confirm": {"0"}}, nil); rec.Code != http.StatusSeeOther {
		t.Errorf("POST start without session: %d", rec.Code)
	}
}

func TestTrendsPage(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	ctx := context.Background()
	st.Pool.Exec(ctx, `TRUNCATE admin_panel.daily_stats`)
	if rec := e.do("GET", "/admin/trends", nil, cookie); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Not enough history") {
		t.Fatalf("empty: %d", rec.Code)
	}
	for i := 0; i < 5; i++ {
		day := time.Now().AddDate(0, 0, -i)
		st.Pool.Exec(ctx, `INSERT INTO admin_panel.daily_stats VALUES ($1, $2, 3, 4, 5, 6, now())`, trendsDay(day), 100+i)
	}
	rec := e.do("GET", "/admin/trends?days=30", nil, cookie)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Count(body, `<svg class="chart"`) != 5 || !strings.Contains(body, "Table view") {
		t.Fatalf("with history: %d", rec.Code)
	}
	if !strings.Contains(body, "−4 in this period") {
		t.Fatal("members fell from 104 to 100: delta not shown")
	}
}

type fakeLogs struct{ follow []botlogs.Entry }

func (f fakeLogs) Tail(ctx context.Context, n int) ([]botlogs.Entry, error) {
	return []botlogs.Entry{{Time: time.Now(), Level: "INFO", Message: "<script>alert(1)</script>", Fields: "user_id=1"}}, nil
}
func (f fakeLogs) Follow(ctx context.Context, emit func(botlogs.Entry) error) error {
	for _, e := range f.follow {
		if err := emit(e); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return nil
}

func TestLogsPage(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	if rec := e.do("GET", "/admin/logs", nil, cookie); !strings.Contains(rec.Body.String(), "not configured") {
		t.Fatal("unconfigured logs page")
	}
	e.srv.Logs = fakeLogs{}
	rec := e.do("GET", "/admin/logs", nil, cookie)
	body := rec.Body.String()
	if rec.Code != 200 || strings.Contains(body, "<script>alert") || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("log text must be escaped: %d", rec.Code)
	}
}

func TestLogsStream(t *testing.T) {
	e := newEnv(t)
	cookie := e.signIn()
	e.srv.Logs = fakeLogs{follow: []botlogs.Entry{{Level: "ERROR", Message: "boom"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest("GET", "/admin/logs/stream", nil).WithContext(ctx)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Type") != "text/event-stream" || !strings.Contains(rec.Body.String(), `data: {"time":"0001-01-01T00:00:00Z","level":"ERROR","message":"boom"}`) {
		t.Fatalf("stream: %q", rec.Body.String())
	}
	if rec := e.do("GET", "/admin/logs/stream", nil, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("stream without session: %d", rec.Code)
	}
}
