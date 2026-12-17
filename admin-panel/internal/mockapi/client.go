//go:build staging

// Package mockapi drives mock-mensa-api's control plane: the fake Mensa membership API the
// staging bot verifies members against.
//
// STAGING ONLY. Every file of this package carries the `staging` build tag, so a production
// build (no tags) does not compile it at all: the production binary cannot reach this code.
package mockapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Member is a fake Mensa member, as the mock stores it.
type Member struct {
	Email        string `json:"email"`
	MemberNumber int64  `json:"member_number"`
	Name         string `json:"name"`
	Active       bool   `json:"active"`
}

// Pending is a verification request the "Mensa app" has not answered yet.
type Pending struct {
	Token        string    `json:"token"`
	Email        string    `json:"email"`
	MemberNumber int64     `json:"member_number"`
	CreatedAt    time.Time `json:"created_at"`
}

// State is everything the mock knows.
type State struct {
	Mode          string    `json:"mode"`
	CallbackDelay string    `json:"callback_delay"`
	AcceptAny     bool      `json:"accept_any"`
	Members       []Member  `json:"members"`
	Pending       []Pending `json:"pending"`
}

// Client talks to the mock's /_control API.
type Client struct {
	BaseURL string // e.g. http://mock-mensa-api:8081
	HTTP    *http.Client
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("mock-mensa-api unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("mock-mensa-api: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// State reads the mock's members, mode and pending requests.
func (c *Client) State(ctx context.Context) (State, error) {
	var s State
	return s, c.do(ctx, http.MethodGet, "/_control/state", nil, &s)
}

// SetMode sets what the fake app answers: auto, reject or manual.
func (c *Client) SetMode(ctx context.Context, mode string) error {
	return c.do(ctx, http.MethodPost, "/_control/mode/"+url.PathEscape(mode), nil, nil)
}

// SetAcceptAny makes any (email, number) pair a member, or stops doing so.
func (c *Client) SetAcceptAny(ctx context.Context, on bool) error {
	v := "off"
	if on {
		v = "on"
	}
	return c.do(ctx, http.MethodPost, "/_control/accept-any/"+v, nil, nil)
}

// SetActive makes a member's membership active or expired.
func (c *Client) SetActive(ctx context.Context, number int64, active bool) error {
	state := "expired"
	if active {
		state = "active"
	}
	return c.do(ctx, http.MethodPost, "/_control/members/"+strconv.FormatInt(number, 10)+"/"+state, nil, nil)
}

// AddMember adds a member, or replaces the one with the same number.
func (c *Client) AddMember(ctx context.Context, m Member) error {
	return c.do(ctx, http.MethodPost, "/_control/members/add", m, nil)
}

// RemoveMember deletes a member: the API stops knowing their number.
func (c *Client) RemoveMember(ctx context.Context, number int64) error {
	return c.do(ctx, http.MethodDelete, "/_control/members/"+strconv.FormatInt(number, 10), nil, nil)
}

// Answer fires the app's answer to a pending request: approve or reject.
func (c *Client) Answer(ctx context.Context, token string, approve bool) error {
	action := "reject"
	if approve {
		action = "approve"
	}
	return c.do(ctx, http.MethodPost, "/_control/"+action+"/"+url.PathEscape(token), nil, nil)
}
