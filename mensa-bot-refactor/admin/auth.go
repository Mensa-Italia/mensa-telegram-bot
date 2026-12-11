// Package admin serves the web admin panel under /admin/.
//
// There are no passwords. A bot admin sends /panel to the bot and gets a one-time link in a
// DM; opening it exchanges the link's token for a session cookie. Being a bot admin is
// re-checked on every request, so the panel is exactly as open as the admin commands.
//
// Everything the panel shows is aggregated: no names, e-mails or member numbers.
package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
)

const (
	// LoginTTL is how long a /panel link stays valid. Short: the link sits in a chat.
	LoginTTL = 10 * time.Minute

	// SessionTTL is how long a panel session lasts before /panel is needed again.
	SessionTTL = 12 * time.Hour
)

// errInvalidToken covers unknown, expired and already used tokens alike: the caller must
// not learn which.
var errInvalidToken = errors.New("invalid or expired token")

// now is swapped by tests.
var now = time.Now

func newToken() (raw, hash string, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, hashToken(raw), nil
}

func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func storeToken(kind string, adminID int64, ttl time.Duration) (string, error) {
	raw, hash, err := newToken()
	if err != nil {
		return "", err
	}
	t := now()
	row := &database.AdminToken{Hash: hash, Kind: kind, AdminID: adminID, ExpiresAt: t.Add(ttl), CreatedAt: t}
	if err := database.Get().Create(row).Error; err != nil {
		return "", err
	}
	return raw, nil
}

// IssueLoginToken creates a one-time login token for adminID. The caller must already have
// checked that adminID is a bot admin. Expired tokens are purged on the way.
func IssueLoginToken(adminID int64) (string, error) {
	database.Get().Where("expires_at <= ?", now()).Delete(&database.AdminToken{})
	return storeToken(database.AdminTokenLogin, adminID, LoginTTL)
}

// redeemLogin consumes a login token and opens a session for its admin. The token is
// deleted in the same statement that reads it, so two concurrent redeems cannot both win.
func redeemLogin(raw string) (session string, adminID int64, err error) {
	if raw == "" {
		return "", 0, errInvalidToken
	}
	var rows []database.AdminToken
	res := database.Get().Clauses(clause.Returning{}).
		Where("hash = ? AND kind = ? AND expires_at > ?", hashToken(raw), database.AdminTokenLogin, now()).
		Delete(&rows)
	if res.Error != nil {
		return "", 0, res.Error
	}
	if len(rows) != 1 {
		return "", 0, errInvalidToken
	}
	adminID = rows[0].AdminID
	session, err = storeToken(database.AdminTokenSession, adminID, SessionTTL)
	return session, adminID, err
}

// sessionAdmin returns the admin a session token belongs to, provided the session is live
// AND its owner is still a bot admin.
func sessionAdmin(raw string) (int64, error) {
	if raw == "" {
		return 0, errInvalidToken
	}
	var rows []database.AdminToken
	err := database.Get().
		Where("hash = ? AND kind = ? AND expires_at > ?", hashToken(raw), database.AdminTokenSession, now()).
		Limit(1).Find(&rows).Error
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, errInvalidToken
	}
	isAdmin, err := database.NewUserRepository().IsBotAdmin(rows[0].AdminID)
	if err != nil {
		return 0, err
	}
	if !isAdmin {
		return 0, errInvalidToken
	}
	return rows[0].AdminID, nil
}

func revokeSession(raw string) {
	if raw == "" {
		return
	}
	database.Get().Where("hash = ? AND kind = ?", hashToken(raw), database.AdminTokenSession).Delete(&database.AdminToken{})
}

// PanelURL is the panel's public base URL (no trailing slash): ADMIN_PANEL_URL, or else
// the scheme and host of CALLME_BASE_URL, which is already the bot's public address.
// Empty when neither is set.
func PanelURL() string {
	if u := strings.TrimRight(os.Getenv("ADMIN_PANEL_URL"), "/"); u != "" {
		return u
	}
	u, err := url.Parse(os.Getenv("CALLME_BASE_URL"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/admin"
}

// LoginLink is the URL to put in the /panel DM.
func LoginLink(token string) string {
	return PanelURL() + "/login?t=" + url.QueryEscape(token)
}
