package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func testServer() *server {
	return &server{pending: map[string]Pending{}, mode: ModeAuto, members: parseMembers(defaultMembers)}
}

func do(t *testing.T, h http.HandlerFunc, method, target, pattern, body string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc(method+" "+pattern, h)
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

// valid asks /v1/valid about a member number, as the bot's expiry sweep does.
func valid(t *testing.T, s *server, number string) (int, bool) {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/valid", strings.NewReader(url.Values{"member_id": {number}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.handleValid(rec, req)
	var out struct {
		Active bool `json:"is_membership_active"`
	}
	_ = json.NewDecoder(rec.Body).Decode(&out)
	return rec.Code, out.Active
}

func TestExpireAndReactivateOneMember(t *testing.T) {
	s := testServer()

	if code, active := valid(t, s, "12345"); code != 200 || !active {
		t.Fatalf("seeded member should start active, got %d %v", code, active)
	}
	if rec := do(t, s.handleSetActive(false), "POST", "/_control/members/12345/expired", "/_control/members/{number}/expired", ""); rec.Code != 200 {
		t.Fatalf("expire: %d %s", rec.Code, rec.Body)
	}
	if _, active := valid(t, s, "12345"); active {
		t.Fatal("an expired member must be reported inactive")
	}
	if rec := do(t, s.handleSetActive(true), "POST", "/_control/members/12345/active", "/_control/members/{number}/active", ""); rec.Code != 200 {
		t.Fatalf("reactivate: %d", rec.Code)
	}
	if _, active := valid(t, s, "12345"); !active {
		t.Fatal("a reactivated member must be reported active")
	}
	if rec := do(t, s.handleSetActive(false), "POST", "/_control/members/999/expired", "/_control/members/{number}/expired", ""); rec.Code != 404 {
		t.Fatalf("unknown member: want 404, got %d", rec.Code)
	}
}

func TestAddReplaceAndRemoveMember(t *testing.T) {
	s := testServer()

	add := func(body string) int {
		return do(t, s.handleAddMember, "POST", "/_control/members/add", "/_control/members/add", body).Code
	}
	if c := add(`{"email":"luca@mensa.it","member_number":555,"name":"Luca","active":true}`); c != 200 {
		t.Fatalf("add: %d", c)
	}
	if c := add(`{"email":"luca2@mensa.it","member_number":555,"active":false}`); c != 200 {
		t.Fatalf("replace: %d", c)
	}
	if len(s.members) != 3 {
		t.Fatalf("same number must replace, not append: %+v", s.members)
	}
	if _, active := valid(t, s, "555"); active {
		t.Fatal("the replacement should be inactive")
	}
	if c := add(`{"email":"","member_number":1}`); c != 400 {
		t.Fatalf("missing email: want 400, got %d", c)
	}

	if rec := do(t, s.handleRemoveMember, "DELETE", "/_control/members/555", "/_control/members/{number}", ""); rec.Code != 204 {
		t.Fatalf("remove: %d", rec.Code)
	}
	if code, _ := valid(t, s, "555"); code != 404 {
		t.Fatalf("a removed member must be unknown to /valid, got %d", code)
	}
}

func TestAcceptAnyToggle(t *testing.T) {
	s := testServer()
	if rec := do(t, s.handleAcceptAny, "POST", "/_control/accept-any/on", "/_control/accept-any/{onoff}", ""); rec.Code != 200 || !s.acceptAny {
		t.Fatalf("on: %d %v", rec.Code, s.acceptAny)
	}
	if code, active := valid(t, s, "424242"); code != 200 || !active {
		t.Fatalf("accept-any should accept an unknown number, got %d %v", code, active)
	}
	if rec := do(t, s.handleAcceptAny, "POST", "/_control/accept-any/maybe", "/_control/accept-any/{onoff}", ""); rec.Code != 400 {
		t.Fatalf("bad value: want 400, got %d", rec.Code)
	}
}
