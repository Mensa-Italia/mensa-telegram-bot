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
		w.Write(frame(1, "2026-12-11T10:00:00.000000000Z {\"level\":\"INFO\",\"message\":\"hello\"}\n"))
		w.Write(frame(2, "2026-12-11T10:00:01.000000000Z boom\n"))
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
	q := f.reqs[0].URL.Query()
	if q.Get("tail") != "2000" || q.Get("since") != "123" || q.Get("follow") != "1" || q.Get("timestamps") != "1" {
		t.Fatalf("query %v", q)
	}
}

func TestRelayStreamsLines(t *testing.T) {
	_, sock := startFakeDocker(t)
	r := &Relay{Socket: sock, Container: "fake-bot", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/logs", nil))
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if rec.Code != 200 || len(lines) != 2 || !strings.HasSuffix(lines[1], " boom") {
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
