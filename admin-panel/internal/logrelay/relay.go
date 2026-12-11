// Package logrelay is the only part of the panel that can see Docker: a tiny HTTP server
// that streams the logs of ONE target (the bot's Swarm service) and nothing else.
//
// It runs as its own container (`admin-panel -logrelay`) with the Docker socket mounted, on
// a private network that only the panel joins, with no Traefik route. Whatever a request
// says, it can only ever read the configured target's logs: the target comes from the
// environment, and the only request inputs are two integers (tail, since) and a boolean.
package logrelay

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// Relay serves GET /logs.
type Relay struct {
	// Socket is the Docker socket, e.g. /var/run/docker.sock.
	Socket string
	// Service is the Swarm service to read (production). Container is used instead when set
	// (the local bench, where Docker is not in Swarm mode).
	Service   string
	Container string
	Log       *slog.Logger
}

// MaxTail caps how many past lines one request may ask for.
const MaxTail = 2000

// Window is how far back a non-follow request reads before keeping the last `tail` lines.
const Window = 7 * 24 * time.Hour

func (r *Relay) client() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", r.Socket)
		},
	}}
}

func (r *Relay) target() string {
	if r.Container != "" {
		return "/containers/" + url.PathEscape(r.Container) + "/logs"
	}
	return "/services/" + url.PathEscape(r.Service) + "/logs"
}

// Handler returns the relay's routes: GET /logs and GET /health.
func (r *Relay) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"status":"ok"}`)) })
	mux.HandleFunc("GET /logs", r.logs)
	return mux
}

// logs streams the target's log lines as text, one per line, each prefixed with Docker's
// RFC3339Nano timestamp.
//
//	?tail=N    the last N lines of the past Window (default 300, max MaxTail)
//	?follow=1  instead: only new lines, streamed until the client leaves
//
// Docker's own `tail` parameter is NEVER used. On the production daemon (Docker 24.0.2,
// json-file) a tail larger than the number of lines in the file makes the request hang
// forever; the bot logs little, so that is the normal case. The relay reads by `since`
// instead and keeps the last N lines itself.
func (r *Relay) logs(w http.ResponseWriter, req *http.Request) {
	tail := 300
	if v, err := strconv.Atoi(req.URL.Query().Get("tail")); err == nil && v >= 0 {
		tail = min(v, MaxTail)
	}
	follow := req.URL.Query().Get("follow") == "1"
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "timestamps": {"1"}}
	if follow {
		q.Set("follow", "1")
		q.Set("since", strconv.FormatInt(time.Now().Unix(), 10))
	} else {
		q.Set("since", strconv.FormatInt(time.Now().Add(-Window).Unix(), 10))
	}

	dreq, err := http.NewRequestWithContext(req.Context(), http.MethodGet, "http://docker"+r.target()+"?"+q.Encode(), nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusInternalServerError)
		return
	}
	resp, err := r.client().Do(dreq)
	if err != nil {
		r.Log.Error("logrelay: docker unreachable", "error", err)
		http.Error(w, "docker unreachable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		r.Log.Error("logrelay: docker refused", "status", resp.StatusCode, "body", string(body))
		http.Error(w, fmt.Sprintf("docker answered %d", resp.StatusCode), http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if follow {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	}
	flusher, _ := w.(http.Flusher)
	if follow {
		if flusher != nil {
			flusher.Flush() // send the headers now, not at the first log line
		}
		err = Demux(resp.Body, func(line string) error {
			if _, err := io.WriteString(w, line+"\n"); err != nil {
				return err
			}
			if flusher != nil {
				flusher.Flush()
			}
			return nil
		})
	} else {
		ring := make([]string, 0, tail)
		err = Demux(resp.Body, func(line string) error {
			if tail == 0 {
				return nil
			}
			if len(ring) == tail {
				ring = ring[1:]
			}
			ring = append(ring, line)
			return nil
		})
		for _, line := range ring {
			if _, werr := io.WriteString(w, line+"\n"); werr != nil {
				break
			}
		}
	}
	if err != nil && req.Context().Err() == nil {
		r.Log.Warn("logrelay: stream ended", "error", err)
	}
}

// Demux splits Docker's log stream into lines. Without a TTY, Docker multiplexes stdout and
// stderr in frames: an 8-byte header (stream type, 3 zero bytes, big-endian length), then
// the payload. A payload may hold several lines, or part of one.
func Demux(r io.Reader, emit func(line string) error) error {
	br := bufio.NewReader(r)
	var hdr [8]byte
	var partial []byte
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if len(partial) > 0 {
				emit(string(partial))
			}
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil
			}
			return err
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		payload := make([]byte, n)
		if _, err := io.ReadFull(br, payload); err != nil {
			return err
		}
		partial = append(partial, payload...)
		for {
			i := indexByte(partial, '\n')
			if i < 0 {
				break
			}
			if err := emit(string(partial[:i])); err != nil {
				return err
			}
			partial = partial[i+1:]
		}
	}
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}
