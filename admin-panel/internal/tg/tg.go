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
		return fmt.Errorf("sendMessage: request failed")
	}
	defer resp.Body.Close()
	var body struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if !body.OK {
		return fmt.Errorf("sendMessage: %d %s", resp.StatusCode, body.Description)
	}
	return nil
}
