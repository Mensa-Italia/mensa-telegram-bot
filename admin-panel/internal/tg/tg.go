// Package tg sends Telegram messages with the bot's token.
//
// It ONLY ever calls sendMessage. It must never call getUpdates or setWebhook: Telegram
// allows one update consumer per token, and that is the bot. Sending does not compete with
// the bot's polling.
package tg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Sender sends a message to one chat.
type Sender interface {
	Send(ctx context.Context, chatID int64, html string) error
}

// APIError is an error answer from Telegram.
type APIError struct {
	Code        int
	Description string
	RetryAfter  time.Duration // set on 429
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram: %d %s", e.Code, e.Description)
}

// Blocked reports whether the user cannot be reached at all: they blocked the bot, deleted
// their account, or never started it. Retrying is pointless.
func Blocked(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Code == http.StatusForbidden
}

// RetryAfter returns how long Telegram asked to wait (429), or 0.
func RetryAfter(err error) time.Duration {
	var e *APIError
	if errors.As(err, &e) && e.Code == http.StatusTooManyRequests {
		return e.RetryAfter
	}
	return 0
}

// Client calls the Bot API.
type Client struct {
	Token   string
	BaseURL string // default https://api.telegram.org
	HTTP    *http.Client
}

// New returns a Client for token.
func New(token string) *Client {
	return &Client{Token: token, BaseURL: "https://api.telegram.org", HTTP: &http.Client{Timeout: 15 * time.Second}}
}

// Send posts an HTML message with link previews disabled (a preview would make Telegram
// fetch the link itself).
func (c *Client) Send(ctx context.Context, chatID int64, html string) error {
	form := url.Values{
		"chat_id":              {strconv.FormatInt(chatID, 10)},
		"text":                 {html},
		"parse_mode":           {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/bot"+c.Token+"/sendMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("sendMessage: bad request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		// The URL holds the token: never let it into an error message.
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("sendMessage: request failed")
	}
	defer resp.Body.Close()
	var body struct {
		OK          bool   `json:"ok"`
		ErrorCode   int    `json:"error_code"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if !body.OK {
		code := body.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &APIError{Code: code, Description: body.Description, RetryAfter: time.Duration(body.Parameters.RetryAfter) * time.Second}
	}
	return nil
}

// LogSender only logs what it would send. For the local bench without a bot (DEV_LOG_LINKS).
type LogSender struct {
	Log   func(msg string, args ...any)
	Delay time.Duration // pretend network latency
}

// Send logs the message.
func (l LogSender) Send(ctx context.Context, chatID int64, html string) error {
	if l.Delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.Delay):
		}
	}
	l.Log("DEV: would send a Telegram message", "chat_id", chatID, "chars", len(html))
	return nil
}
