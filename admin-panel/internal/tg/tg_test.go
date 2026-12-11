package tg

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSend(t *testing.T) {
	var got *http.Request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		got = r
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := New("123:SECRET")
	c.BaseURL = srv.URL
	if err := c.Send(context.Background(), 42, "<b>hi</b>"); err != nil {
		t.Fatal(err)
	}
	if got.URL.Path != "/bot123:SECRET/sendMessage" {
		t.Fatalf("path %s: the panel may only call sendMessage", got.URL.Path)
	}
	if got.Form.Get("chat_id") != "42" || got.Form.Get("parse_mode") != "HTML" || got.Form.Get("link_preview_options") != `{"is_disabled":true}` {
		t.Fatalf("form %v", got.Form)
	}
}

func TestErrorsNeverContainTheToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
		w.Write([]byte(`{"ok":false,"description":"Forbidden: bot was blocked by the user"}`))
	}))
	c := New("123:SECRET")
	c.BaseURL = srv.URL
	err := c.Send(context.Background(), 42, "x")
	if err == nil || !strings.Contains(err.Error(), "blocked") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("telegram error: %v", err)
	}
	srv.Close() // now unreachable
	if err := c.Send(context.Background(), 42, "x"); err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("network error: %v", err)
	}
}

func TestErrorClassification(t *testing.T) {
	for _, tc := range []struct {
		body    string
		blocked bool
		retry   string
	}{
		{`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, true, "0s"},
		{`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`, false, "7s"},
		{`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, false, "0s"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(tc.body)) }))
		c := New("1:x")
		c.BaseURL = srv.URL
		err := c.Send(context.Background(), 1, "x")
		srv.Close()
		if Blocked(err) != tc.blocked || RetryAfter(err).String() != tc.retry {
			t.Errorf("%s: blocked=%v retry=%v", tc.body, Blocked(err), RetryAfter(err))
		}
	}
}
