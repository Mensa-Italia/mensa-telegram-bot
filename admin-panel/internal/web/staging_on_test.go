//go:build staging

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
)

// fakeMock stands in for mock-mensa-api's control plane and records what the panel asked.
var fakeMock = struct {
	sync.Mutex
	calls []string
	srv   *httptest.Server
}{}

func init() {
	fakeMock.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fakeMock.Lock()
		fakeMock.calls = append(fakeMock.calls, r.Method+" "+r.URL.Path)
		fakeMock.Unlock()
		if r.URL.Path == "/_control/state" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode": "auto", "callback_delay": "2s", "accept_any": false,
				"members": []map[string]any{{"email": "mario.rossi@mensa.it", "member_number": 12345, "name": "Mario Rossi", "active": true}},
				"pending": []map[string]any{{"token": "tok123", "email": "anna@mensa.it", "member_number": 67890}},
			})
			return
		}
		if strings.Contains(r.URL.Path, "/999/") {
			http.Error(w, "no member with that number", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	// Every test in a staging build constructs the handler, which refuses to start without these.
	os.Setenv("STAGING", "true")
	os.Setenv("MOCK_API_URL", fakeMock.srv.URL)
}

func mockCalls() []string {
	fakeMock.Lock()
	defer fakeMock.Unlock()
	out := append([]string(nil), fakeMock.calls...)
	fakeMock.calls = nil
	return out
}

func TestStagingMockPage(t *testing.T) {
	if !IsStagingBuild {
		t.Fatal("this file only builds with -tags staging")
	}
	e := newEnv(t)
	c := e.signIn()
	mockCalls()

	page := e.do("GET", "/admin/mock", nil, c)
	if page.Code != 200 {
		t.Fatalf("GET /admin/mock: %d %s", page.Code, page.Body)
	}
	body := page.Body.String()
	for _, want := range []string{"STAGING", "mario.rossi@mensa.it", "12345", "anna@mensa.it", "/admin/mock/members/12345/expired"} {
		if !strings.Contains(body, want) {
			t.Fatalf("page is missing %q", want)
		}
	}

	actions := map[string]string{
		"/admin/mock/members/12345/expired":  "POST /_control/members/12345/expired",
		"/admin/mock/members/12345/active":   "POST /_control/members/12345/active",
		"/admin/mock/members/12345/remove":   "DELETE /_control/members/12345",
		"/admin/mock/pending/tok123/approve": "POST /_control/approve/tok123",
		"/admin/mock/pending/tok123/reject":  "POST /_control/reject/tok123",
	}
	for path, want := range actions {
		mockCalls()
		rec := e.do("POST", path, url.Values{}, c)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("%s: want 303, got %d %s", path, rec.Code, rec.Body)
		}
		if got := mockCalls(); len(got) != 1 || got[0] != want {
			t.Fatalf("%s: mock got %v, want %q", path, got, want)
		}
	}

	mockCalls()
	if rec := e.do("POST", "/admin/mock/mode", url.Values{"mode": {"manual"}}, c); rec.Code != http.StatusSeeOther {
		t.Fatalf("mode: %d", rec.Code)
	}
	if rec := e.do("POST", "/admin/mock/accept-any", url.Values{"on": {"true"}}, c); rec.Code != http.StatusSeeOther {
		t.Fatalf("accept-any: %d", rec.Code)
	}
	add := url.Values{"email": {"luca@mensa.it"}, "number": {"555"}, "name": {"Luca"}, "active": {"true"}}
	if rec := e.do("POST", "/admin/mock/members", add, c); rec.Code != http.StatusSeeOther {
		t.Fatalf("add: %d", rec.Code)
	}
	got := mockCalls()
	want := []string{"POST /_control/mode/manual", "POST /_control/accept-any/on", "POST /_control/members/add"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("mock calls: got %v, want %v", got, want)
	}

	// A failure from the mock is shown on the page, not swallowed.
	rec := e.do("POST", "/admin/mock/members/999/expired", url.Values{}, c)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no member with that number") {
		t.Fatalf("mock error: want 400 with the reason, got %d", rec.Code)
	}
	if rec := e.do("POST", "/admin/mock/members", url.Values{"email": {"x@y.it"}, "number": {"abc"}}, c); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad number: want 400, got %d", rec.Code)
	}
}

func TestStagingMockPageNeedsSignIn(t *testing.T) {
	e := newEnv(t)
	mockCalls()
	if rec := e.do("POST", "/admin/mock/members/12345/expired", url.Values{}, nil); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/login" {
		t.Fatalf("anonymous: want redirect to login, got %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if got := mockCalls(); len(got) != 0 {
		t.Fatalf("an anonymous request reached the mock: %v", got)
	}
}

func TestStagingBuildRefusesToStartWithoutStagingEnv(t *testing.T) {
	t.Setenv("STAGING", "")
	defer func() {
		if recover() == nil {
			t.Fatal("a staging build without STAGING=true must refuse to start")
		}
	}()
	(&Server{}).registerStaging(http.NewServeMux())
}
