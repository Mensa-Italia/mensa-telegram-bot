// Package members is the one place where the panel writes to the bot's tables: an admin
// finds, adds or removes a member. db/role.sql grants exactly these statements.
//
// Removing is what the bot's /elimina does: the profile goes, and in the same transaction
// every group the member is in is queued in pending_removals, which the bot drains by
// kicking them. Deleting the users row alone would leave them inside the groups, untracked.
package members

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/broadcast"
)

// SearchLimit caps the results of one search.
const SearchLimit = 50

var (
	// ErrNotFound means there is no member with that Telegram ID.
	ErrNotFound = errors.New("no member with that Telegram ID")
	// ErrIDTaken means the Telegram account is already registered.
	ErrIDTaken = errors.New("that Telegram ID is already registered")
	// ErrEmailTaken means another member holds the e-mail.
	ErrEmailTaken = errors.New("that e-mail is already registered")
	// ErrNoGrant means db/role.sql has not been applied since member management was added.
	ErrNoGrant = errors.New("the panel's database role may not manage members: run db/role.sql again")
)

// Member is one row of the bot's users table.
type Member struct {
	TelegramID    int64
	Email         string
	FirstName     string
	LastName      string
	MemberNumber  int64
	International bool
	Language      string
	Groups        int // groups the bot has them recorded in
}

const selectMember = `
	SELECT u.telegram_id, u.mensa_email, u.first_name, u.last_name, u.member_number,
	       coalesce(u.is_international, false), coalesce(u.language, ''),
	       (SELECT count(*) FROM public.groups_associations a WHERE a.user_id = u.telegram_id)
	FROM public.users u `

func query(ctx context.Context, pool *pgxpool.Pool, where string, args ...any) ([]Member, error) {
	rows, err := pool.Query(ctx, selectMember+where, args...)
	if err != nil {
		return nil, grantErr(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
	return out, grantErr(err)
}

// Search finds members by Telegram ID or member number (a number), e-mail (with an @) or
// part of their name.
func Search(ctx context.Context, pool *pgxpool.Pool, q string) ([]Member, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, nil
	}
	const order = ` ORDER BY u.last_name, u.first_name, u.telegram_id LIMIT `
	limit := strconv.Itoa(SearchLimit)
	if n, err := strconv.ParseInt(q, 10, 64); err == nil {
		return query(ctx, pool, `WHERE u.telegram_id = $1 OR u.member_number = $1`+order+limit, n)
	}
	if strings.Contains(q, "@") {
		return query(ctx, pool, `WHERE lower(u.mensa_email) = lower($1)`+order+limit, q)
	}
	// strpos, not LIKE: a % or _ typed by the admin is just a character.
	return query(ctx, pool, `WHERE strpos(lower(u.first_name || ' ' || u.last_name), lower($1)) > 0`+order+limit, q)
}

// Get returns one member.
func Get(ctx context.Context, pool *pgxpool.Pool, telegramID int64) (Member, error) {
	found, err := query(ctx, pool, `WHERE u.telegram_id = $1`, telegramID)
	if err != nil {
		return Member{}, err
	}
	if len(found) == 0 {
		return Member{}, ErrNotFound
	}
	return found[0], nil
}

// Remove deletes a member's profile and queues their group removals. It returns how many
// groups were queued.
func Remove(ctx context.Context, pool *pgxpool.Pool, telegramID int64) (int64, error) {
	var queued int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO public.pending_removals (user_id, group_id, attempts, created_at, updated_at)
			SELECT user_id, group_id, 0, now(), now() FROM public.groups_associations WHERE user_id = $1
			ON CONFLICT (user_id, group_id) DO NOTHING`, telegramID)
		if err != nil {
			return err
		}
		queued = tag.RowsAffected()
		// The associations cascade away with the row.
		tag, err = tx.Exec(ctx, `DELETE FROM public.users WHERE telegram_id = $1`, telegramID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
	return queued, grantErr(err)
}

var (
	// The same address rules as the bot: registration for Italians, /manual_add for the rest.
	mensaEmail = regexp.MustCompile(`^[a-zA-Z0-9._+\-]+@mensa\.it$`)
	anyEmail   = regexp.MustCompile(`^[^@\s]+@[^@\s.]+\.[^@\s]+$`)
)

// Normalise trims and lower-cases what the admin typed and reports what is wrong with it.
func (m *Member) Normalise() error {
	m.Email = strings.ToLower(strings.TrimSpace(m.Email))
	m.FirstName = strings.TrimSpace(m.FirstName)
	m.LastName = strings.TrimSpace(m.LastName)
	switch {
	case m.TelegramID <= 0:
		return errors.New("the Telegram ID must be a positive number")
	case m.MemberNumber <= 0:
		return errors.New("the member number must be a positive number")
	case m.FirstName == "" || m.LastName == "":
		return errors.New("first and last name are required")
	case !m.International && !mensaEmail.MatchString(m.Email):
		return errors.New("an Italian member needs an @mensa.it address; otherwise tick International")
	case !anyEmail.MatchString(m.Email):
		return errors.New("that is not an e-mail address")
	case !slices.Contains(broadcast.Languages, m.Language):
		return fmt.Errorf("unknown language %q", m.Language)
	}
	return nil
}

// Add registers a member by hand. is_bot_admin is not granted to the panel: it takes its
// default, and ADMIN_TELEGRAM_IDS alone decides who administers the bot.
func Add(ctx context.Context, pool *pgxpool.Pool, m Member) error {
	if err := m.Normalise(); err != nil {
		return err
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.users WHERE lower(mensa_email) = $1)`, m.Email).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return ErrEmailTaken
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number, is_international, language)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			m.TelegramID, m.Email, m.FirstName, m.LastName, m.MemberNumber, m.International, m.Language)
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" { // unique_violation: the primary key
		return ErrIDTaken
	}
	return grantErr(err)
}

func grantErr(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42501" { // insufficient_privilege
		return ErrNoGrant
	}
	return err
}
