package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
)

// DefaultTimeout bounds every call to the Mensa Italia API.
const DefaultTimeout = 15 * time.Second

// MemberNumber is a Mensa membership number.
//
// It is a DISTINCT type on purpose: the legacy cleanup routine passed a Telegram ID
// where a member number was expected, which made the API report every member as
// inactive and would have kicked + deleted the entire membership. Passing a Telegram
// ID here is now a compile error.
type MemberNumber int64

func (m MemberNumber) String() string {
	return strconv.FormatInt(int64(m), 10)
}

// CheckValidityResponse is the response of POST {API_ENDPOINT}/valid.
// The field names are snake_case: this is what the real API emits. A camelCase tag
// here would silently decode IsMembershipActive as false for EVERY member, which the
// cleanup sweep would read as "everyone expired" — so the tag must stay snake_case.
type CheckValidityResponse struct {
	Username           string `json:"username"`
	Name               string `json:"name"`
	IsMembershipActive bool   `json:"is_membership_active"`
}

// MensaAPIClient handles communication with the Mensa Italia API
type MensaAPIClient struct {
	endpoint    string
	bearerToken string
	httpClient  *http.Client
}

// NewMensaAPIClient creates a new Mensa API client from API_ENDPOINT and API_BEARER_TOKEN.
func NewMensaAPIClient() *MensaAPIClient {
	return &MensaAPIClient{
		endpoint:    strings.TrimRight(os.Getenv("API_ENDPOINT"), "/"),
		bearerToken: os.Getenv("API_BEARER_TOKEN"),
		httpClient:  &http.Client{Timeout: DefaultTimeout},
	}
}

// url is the full URL for a path. API_ENDPOINT is a BASE: the paths below are appended to
// it, so https://host/api/cs/exapp + "request" -> https://host/api/cs/exapp/request.
func (c *MensaAPIClient) url(path string) string {
	return fmt.Sprintf("%s/%s", c.endpoint, path)
}

func (c *MensaAPIClient) post(ctx context.Context, path string, form url.Values) (*http.Response, error) {
	if c.endpoint == "" {
		return nil, fmt.Errorf("mensa api: API_ENDPOINT is not set")
	}

	url := c.url(path)
	logger.Info("mensa api: sending request", map[string]interface{}{"url": url})

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("mensa api: failed to create request: %w", err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", c.bearerToken))

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mensa api: POST %s failed: %w", url, err)
	}
	logger.Info("mensa api: response", map[string]interface{}{"url": url, "status": resp.StatusCode})
	return resp, nil
}

// CheckMembershipValidity asks the Mensa API whether the given MEMBERSHIP NUMBER
// (never a Telegram ID) corresponds to an active membership.
// It returns an error rather than a false negative when the API cannot be reached: the
// caller (the cleanup sweep) MUST NOT treat an error as "membership expired".
func (c *MensaAPIClient) CheckMembershipValidity(ctx context.Context, memberNumber MemberNumber) (*CheckValidityResponse, error) {
	resp, err := c.post(ctx, "valid", url.Values{"member_id": {memberNumber.String()}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w (status 404 from POST %s: %s)", ErrMembershipNotFound, c.url("valid"), bodySnippet(resp))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mensa api: POST %s returned status %d: %s", c.url("valid"), resp.StatusCode, bodySnippet(resp))
	}

	var result CheckValidityResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("mensa api: failed to decode /valid response: %w", err)
	}

	return &result, nil
}

// ErrMembershipNotFound means /valid answered 404: the API does not know (or no longer
// knows) that membership number. In production this is what a long-lapsed member gets: the
// same numbers that answered 400 for months started answering 404 on 2026-12-10, while
// everyone else kept answering 200.
//
// It is a DEFINITIVE answer about the member, unlike a 5xx or a timeout, so the sweep may
// treat it as "not active" — but only when the same sweep also got real 200s, because a
// /valid path that disappears entirely would 404 for everyone too.
var ErrMembershipNotFound = errors.New("mensa api: membership number not found")

// bodySnippet reads at most 200 bytes of an error response, for the log. Without it a 4xx
// says nothing about WHY the API refused.
func bodySnippet(resp *http.Response) string {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "<empty body>"
	}
	return s
}

// IsMembershipActive is a convenience wrapper over CheckMembershipValidity.
// The bool is only meaningful when err == nil.
func (c *MensaAPIClient) IsMembershipActive(ctx context.Context, memberNumber MemberNumber) (bool, error) {
	result, err := c.CheckMembershipValidity(ctx, memberNumber)
	if err != nil {
		return false, err
	}
	return result.IsMembershipActive, nil
}

// ErrMemberNotFound means the Mensa API gave a DEFINITIVE answer: no member exists with
// that (email, membership number) pair.
//
// It exists to separate "we know you are not a member" from "we could not ask". Collapsing
// the two — as the code did before — tells a real member their email and membership number
// are wrong whenever the API is merely unreachable, which is both untrue and unactionable.
// Only this error may be reported to the user as "no such member".
var ErrMemberNotFound = errors.New("mensa api: no member matches that email and membership number")

// RequestVerification asks the Mensa API to push an approval request to the member's
// Mensa app. HTTP 200 means the (email, member number) pair exists and the push was sent;
// the app then calls callmeURL back with {"accepted": bool}.
//
// Returns ErrMemberNotFound only when the API positively rejects the pair (a 4xx). A
// transport failure or a 5xx returns a plain error: the caller must treat that as "try
// again later", never as "you are not a member".
func (c *MensaAPIClient) RequestVerification(ctx context.Context, email string, memberNumber MemberNumber, callmeURL string) error {
	resp, err := c.post(ctx, "request", url.Values{
		"email":      {email},
		"member_id":  {memberNumber.String()},
		"callme_url": {callmeURL},
	})
	if err != nil {
		return err // transport: DNS, timeout, connection refused — NOT a negative answer
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusOK {
		return nil
	}

	// 401/403 are about OUR token, not the member.
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("mensa api: POST %s returned %d, check API_BEARER_TOKEN", c.url("request"), resp.StatusCode)
	}

	// 4xx is the API telling us the pair is not a member. 408/429 are about the request
	// itself, not the member, so they are retryable rather than definitive.
	if resp.StatusCode >= 400 && resp.StatusCode < 500 &&
		resp.StatusCode != http.StatusRequestTimeout && resp.StatusCode != http.StatusTooManyRequests {
		return fmt.Errorf("%w (status %d from POST %s)", ErrMemberNotFound, resp.StatusCode, c.url("request"))
	}

	return fmt.Errorf("mensa api: POST %s returned status %d", c.url("request"), resp.StatusCode)
}
