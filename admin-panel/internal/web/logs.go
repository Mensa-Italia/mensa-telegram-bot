package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/botlogs"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/store"
)

// LogSource is where the bot's logs come from (the log relay in production).
type LogSource interface {
	Tail(ctx context.Context, n int) ([]botlogs.Entry, error)
	Follow(ctx context.Context, emit func(botlogs.Entry) error) error
}

type logsPage struct {
	Configured bool
	Error      string
	Entries    []botlogs.Entry
}

func (s *Server) logsPage(w http.ResponseWriter, r *http.Request, adminID int64) {
	p := logsPage{Configured: s.Logs != nil}
	if s.Logs != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		entries, err := s.Logs.Tail(ctx, 500)
		if err != nil {
			s.Log.Error("reading the bot's logs", "error", err)
			p.Error = err.Error()
		}
		p.Entries = entries
	}
	s.render(w, http.StatusOK, "logs.html", p)
}

// logsStream is a Server-Sent Events stream of new log lines, as JSON.
func (s *Server) logsStream(w http.ResponseWriter, r *http.Request, adminID int64) {
	if s.Logs == nil {
		http.Error(w, "logs are not configured", http.StatusNotFound)
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{}) // the server's WriteTimeout would cut the stream
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	rc.Flush()

	// Sessions are re-checked periodically: a stream must not outlive its session.
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
	defer cancel()

	lines := make(chan botlogs.Entry, 256)
	errc := make(chan error, 1)
	go func() {
		errc <- s.Logs.Follow(ctx, func(e botlogs.Entry) error {
			select {
			case lines <- e:
			default: // the browser is too slow: drop rather than stall the relay
			}
			return ctx.Err()
		})
	}()

	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case err := <-errc:
			if err != nil && ctx.Err() == nil {
				s.Log.Warn("log stream ended", "error", err)
				fmt.Fprintf(w, "event: gone\ndata: {}\n\n")
				rc.Flush()
			}
			return
		case e := <-lines:
			raw, _ := json.Marshal(e)
			if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
				return
			}
			rc.Flush()
		case <-beat.C:
			id, err := s.Store.TokenAdmin(ctx, hashToken(cookieValue(r)), store.KindSession, s.Now())
			if err != nil || !s.Admins[id] {
				fmt.Fprintf(w, "event: signedout\ndata: {}\n\n")
				rc.Flush()
				return
			}
			fmt.Fprint(w, ": keep-alive\n\n")
			rc.Flush()
		}
	}
}

func cookieValue(r *http.Request) string {
	if c, err := r.Cookie(cookieName); err == nil {
		return c.Value
	}
	return ""
}
