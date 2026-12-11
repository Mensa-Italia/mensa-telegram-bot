package botlogs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParse(t *testing.T) {
	e := Parse(`2026-12-11T22:00:01.5Z {"timestamp":"x","level":"warn","message":"Sweep skipped","caller":"cleanup.go:10","fields":{"b":2,"a":"x y"}}`)
	if e.Level != "WARN" || e.Message != "Sweep skipped" || e.Fields != "a=x y b=2" || e.Time.IsZero() || e.Caller != "cleanup.go:10" {
		t.Fatalf("%+v", e)
	}
	r := Parse("2026-12-11T22:00:01Z panic: runtime error")
	if r.Level != "RAW" || r.Message != "panic: runtime error" {
		t.Fatalf("%+v", r)
	}
	if n := Parse("no timestamp at all"); n.Message != "no timestamp at all" {
		t.Fatalf("%+v", n)
	}
}

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("tail") != "2" {
			t.Errorf("tail %s", r.URL.Query().Get("tail"))
		}
		w.Write([]byte("2026-12-11T22:00:01Z {\"level\":\"info\",\"message\":\"a\"}\n2026-12-11T22:00:02Z {\"level\":\"error\",\"message\":\"b\"}\n"))
	}))
	defer srv.Close()
	got, err := (&Client{BaseURL: srv.URL}).Tail(context.Background(), 2)
	if err != nil || len(got) != 2 || got[1].Level != "ERROR" {
		t.Fatalf("%+v %v", got, err)
	}
}
