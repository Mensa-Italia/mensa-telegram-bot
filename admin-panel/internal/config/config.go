package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config is everything the panel reads from the environment.
type Config struct {
	HTTPAddr string
	// PublicURL is the panel's public base, e.g. https://telegrambot.svc.mensa.it/admin.
	// Sign-in links point here.
	PublicURL string
	DSN       string
	BotToken  string
	// Admins is ADMIN_TELEGRAM_IDS, the same list the bot uses: the only source of truth for
	// who is a bot admin.
	Admins map[int64]bool
	// DevLogLinks logs sign-in links instead of sending them, for local testing without a bot.
	DevLogLinks bool
	LogLevel    string
	// BroadcastPerSecond is the broadcast send rate. Telegram allows ~30/s per token, and
	// the bot shares it.
	BroadcastPerSecond float64
	// LogRelayURL is the log relay's address (e.g. http://log-relay:8082). Empty: no logs page.
	LogRelayURL string
}

// Load reads the configuration. Call ExpandFileSecrets first.
func Load() (Config, error) {
	c := Config{
		HTTPAddr:    envOr("HTTP_ADDR", ":8081"),
		PublicURL:   strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		BotToken:    os.Getenv("BOT_TOKEN"),
		DevLogLinks: os.Getenv("DEV_LOG_LINKS") == "true",
		LogLevel:    os.Getenv("LOG_LEVEL"),
		LogRelayURL: strings.TrimRight(os.Getenv("LOG_RELAY_URL"), "/"),
	}
	c.BroadcastPerSecond = 10
	if v := os.Getenv("BROADCAST_PER_SECOND"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f <= 0 || f > 25 {
			return c, fmt.Errorf("BROADCAST_PER_SECOND must be a number in (0, 25]: Telegram allows ~30/s per token and the bot needs the rest")
		}
		c.BroadcastPerSecond = f
	}
	if c.PublicURL == "" {
		return c, fmt.Errorf("PUBLIC_URL is required (e.g. https://telegrambot.svc.mensa.it/admin)")
	}
	if c.BotToken == "" && !c.DevLogLinks {
		return c, fmt.Errorf("BOT_TOKEN is required to send sign-in links (or set DEV_LOG_LINKS=true for local testing)")
	}

	admins, err := ParseAdminIDs(os.Getenv("ADMIN_TELEGRAM_IDS"))
	if err != nil {
		return c, err
	}
	if len(admins) == 0 {
		return c, fmt.Errorf("ADMIN_TELEGRAM_IDS is empty: nobody could sign in")
	}
	c.Admins = admins

	dsn, err := ResolveDSN()
	if err != nil {
		return c, err
	}
	c.DSN = dsn
	return c, nil
}

// ParseAdminIDs parses a comma-separated list of Telegram IDs. Blank entries are ignored; a
// malformed one is an error.
func ParseAdminIDs(raw string) (map[int64]bool, error) {
	ids := map[int64]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("ADMIN_TELEGRAM_IDS: invalid telegram id %q", part)
		}
		ids[id] = true
	}
	return ids, nil
}

// ResolveDSN builds the Postgres DSN: DATABASE_URL if set, else the discrete DB_* variables.
// Use a role of its own (see README): the panel only needs to READ the bot's tables.
func ResolveDSN() (string, error) {
	if u := os.Getenv("DATABASE_URL"); u != "" {
		return u, nil
	}
	host, user, name := os.Getenv("DB_HOST"), os.Getenv("DB_USER"), os.Getenv("DB_NAME")
	if host == "" || user == "" || name == "" {
		return "", fmt.Errorf("set DATABASE_URL, or DB_HOST, DB_USER, DB_PASSWORD and DB_NAME")
	}
	q := fmt.Sprintf("host=%s port=%s user=%s dbname=%s sslmode=%s", host, envOr("DB_PORT", "5432"), user, name, envOr("DB_SSLMODE", "disable"))
	if pw := os.Getenv("DB_PASSWORD"); pw != "" {
		q += " password='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(pw) + "'"
	}
	return q, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
