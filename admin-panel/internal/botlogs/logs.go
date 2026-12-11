// Package logs reads the bot's logs from the log relay and parses them.
package botlogs

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Entry is one log line. The bot logs JSON ({timestamp, level, message, caller, fields});
// anything else (a panic trace, a Go runtime message) comes through as a raw line.
type Entry struct {
	Time    time.Time `json:"time"`
	Level   string    `json:"level"`
	Message string    `json:"message"`
	Caller  string    `json:"caller,omitempty"`
	Fields  string    `json:"fields,omitempty"` // k=v pairs, sorted
}

// Parse turns one relay line ("<docker timestamp> <payload>") into an Entry.
func Parse(line string) Entry {
	var e Entry
	if ts, rest, ok := strings.Cut(line, " "); ok {
		if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			e.Time, line = t, rest
		}
	}
	var j struct {
		Level   string                 `json:"level"`
		Message string                 `json:"message"`
		Caller  string                 `json:"caller"`
		Fields  map[string]interface{} `json:"fields"`
	}
	if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &j) == nil && j.Message != "" {
		e.Level, e.Message, e.Caller = strings.ToUpper(j.Level), j.Message, j.Caller
		keys := make([]string, 0, len(j.Fields))
		for k := range j.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			v, _ := json.Marshal(j.Fields[k])
			parts = append(parts, k+"="+strings.Trim(string(v), `"`))
		}
		e.Fields = strings.Join(parts, " ")
		return e
	}
	e.Level, e.Message = "RAW", line
	return e
}

// Client talks to the relay.
type Client struct {
	BaseURL string // e.g. http://log-relay:8082
	HTTP    *http.Client
}

func (c *Client) get(ctx context.Context, q url.Values, emit func(Entry) error) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/logs?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("log relay unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("log relay answered %d", resp.StatusCode)
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if err := emit(Parse(sc.Text())); err != nil {
			return err
		}
	}
	return sc.Err()
}

// Tail returns the last n lines.
func (c *Client) Tail(ctx context.Context, n int) ([]Entry, error) {
	var out []Entry
	err := c.get(ctx, url.Values{"tail": {strconv.Itoa(n)}}, func(e Entry) error { out = append(out, e); return nil })
	return out, err
}

// Follow streams new lines (from now) until ctx ends or emit fails.
func (c *Client) Follow(ctx context.Context, emit func(Entry) error) error {
	return c.get(ctx, url.Values{"tail": {"0"}, "follow": {"1"}}, emit)
}
