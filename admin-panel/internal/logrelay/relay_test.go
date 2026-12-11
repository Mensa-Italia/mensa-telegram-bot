package logrelay

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func frame(stream byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

func TestDemux(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(frame(1, "a\nb"))   // two lines, the second split across frames
	buf.Write(frame(2, "c\nd\n")) // stderr
	buf.Write(frame(1, "tail"))   // no trailing newline
	var got []string
	if err := Demux(&buf, func(l string) error { got = append(got, l); return nil }); err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, "|") != "a|bc|d|tail" {
		t.Fatalf("got %q", got)
	}
}

// fakeDocker serves the Docker API on a unix socket and records requests.
type fakeDocker struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func startFakeDocker(t *testing.T) (*fakeDocker, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeDocker{}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r)
		f.mu.Unlock()
		// Like the production daemon (Docker 24.0.2, json-file): a `tail` larger than the
		// file never answers.
		if r.URL.Query().Has("tail") && r.URL.Query().Get("tail") != "all" {
			<-r.Context().Done()
			return
		}
		w.Write(frame(1, "2026-12-11T10:00:00.000000000Z hello\n"))
		w.Write(frame(2, "2026-12-11T10:00:01.000000000Z boom\n"))
		w.Write(frame(1, "2026-12-11T10:00:02.000000000Z third\n"))
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return f, sock
}

func TestRelayOnlyReadsTheConfiguredService(t *testing.T) {
	f, sock := startFakeDocker(t)
	r := &Relay{Socket: sock, Service: "mensa-telegram-bot_mensa-bot", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	h := r.Handler()

	for _, target := range []string{
		"/logs?tail=5000&since=123&follow=1",
		"/logs?tail=10&service=evil&container=other",
		"/logs/../containers/x/logs",
		"/services/other/logs",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", target, nil))
		_ = rec
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		t.Fatal("no request reached docker")
	}
	for _, req := range f.reqs {
		if req.Method != "GET" || req.URL.Path != "/services/mensa-telegram-bot_mensa-bot/logs" {
			t.Fatalf("relay called %s %s", req.Method, req.URL.Path)
		}
	}
	for _, req := range f.reqs {
		if q := req.URL.Query(); q.Has("tail") || q.Get("since") == "" || q.Get("timestamps") != "1" {
			t.Fatalf("docker query %v: must use since, never tail", q)
		}
	}
	if q := f.reqs[0].URL.Query(); q.Get("follow") != "1" {
		t.Fatalf("follow not passed: %v", q)
	}
}

// A small log file must not hang the relay (the production bug: tail > lines).
func TestRelayKeepsTheLastLinesItself(t *testing.T) {
	_, sock := startFakeDocker(t)
	r := &Relay{Socket: sock, Service: "bot", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for tail, want := range map[string]string{"500": "hello|boom|third", "2": "boom|third", "0": ""} {
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/logs?tail="+tail, nil)); close(done) }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatalf("tail=%s: the relay hung", tail)
		}
		var msgs []string
		for _, l := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n") {
			if l != "" {
				msgs = append(msgs, l[strings.LastIndex(l, " ")+1:])
			}
		}
		if got := strings.Join(msgs, "|"); got != want {
			t.Errorf("tail=%s: got %q, want %q", tail, strings.Join(msgs, "|"), want)
		}
	}
}

func TestRelayStreamsLines(t *testing.T) {
	_, sock := startFakeDocker(t)
	r := &Relay{Socket: sock, Container: "fake-bot", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/logs", nil))
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if rec.Code != 200 || len(lines) != 3 || !strings.HasSuffix(lines[1], " boom") {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}
}

func TestRelayDockerDown(t *testing.T) {
	r := &Relay{Socket: filepath.Join(t.TempDir(), "nope.sock"), Service: "x", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/logs", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("%d", rec.Code)
	}
}
