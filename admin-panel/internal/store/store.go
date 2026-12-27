// Package store is the panel's only door to Postgres.
//
// Isolation from the bot, which shares the database:
//   - The panel's own tables live in the admin_panel schema. It never creates or alters a
//     table of the bot's (public schema). The only writes to them are in internal/members.
//   - The pool is small (MaxConns) so the panel can never eat the connections the bot needs.
//   - Every statement has a timeout, so a slow panel query cannot hold anything for long.
//     Plain SELECTs take only ACCESS SHARE locks, which never block the bot's writes.
//   - In production it connects as its own role (README), which Postgres itself stops from
//     writing anything in the bot's tables beyond what adding and removing a member takes.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// MaxConns caps the panel's share of Postgres' connections (default max 100).
	MaxConns = 4
	// StatementTimeout bounds every query the panel runs.
	StatementTimeout = 5 * time.Second
	// Schema holds the panel's own tables.
	Schema = "admin_panel"
)

// Store wraps the connection pool.
type Store struct {
	Pool *pgxpool.Pool
}

// Open connects and applies the panel's own migrations.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parsing DSN: %w", err)
	}
	cfg.MaxConns = MaxConns
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = fmt.Sprint(StatementTimeout.Milliseconds())
	cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "10000"
	// Shows up in pg_stat_activity, so the panel's sessions are easy to tell from the bot's.
	cfg.ConnConfig.RuntimeParams["application_name"] = "mensa-admin-panel"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connecting: %w", err)
	}
	s := &Store{Pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrating the %s schema: %w", Schema, err)
	}
	return s, nil
}

// Close releases the pool.
func (s *Store) Close() { s.Pool.Close() }

// migrate creates the panel's schema and tables. It touches nothing outside Schema.
func (s *Store) migrate(ctx context.Context) error {
	var exists bool
	if err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, Schema).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		// Only reached when the schema was not pre-created for the panel's role (README).
		if _, err := s.Pool.Exec(ctx, `CREATE SCHEMA `+Schema); err != nil {
			return err
		}
	}
	_, err := s.Pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS admin_panel.tokens (
			hash       text PRIMARY KEY,
			kind       text NOT NULL,
			admin_id   bigint NOT NULL,
			expires_at timestamptz NOT NULL,
			created_at timestamptz NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS tokens_expires_at ON admin_panel.tokens (expires_at);

		CREATE TABLE IF NOT EXISTS admin_panel.broadcasts (
			id          bigserial PRIMARY KEY,
			created_by  bigint NOT NULL,
			created_at  timestamptz NOT NULL DEFAULT now(),
			status      text NOT NULL,
			texts       jsonb NOT NULL, -- as typed by the admin
			format      text NOT NULL,  -- plain (escaped at send) or html
			total       int NOT NULL DEFAULT 0,
			finished_at timestamptz
		);
		-- At most one broadcast sends at a time, enforced by the database.
		CREATE UNIQUE INDEX IF NOT EXISTS broadcasts_one_sending ON admin_panel.broadcasts ((true)) WHERE status = 'sending';

		CREATE TABLE IF NOT EXISTS admin_panel.broadcast_recipients (
			broadcast_id bigint NOT NULL REFERENCES admin_panel.broadcasts (id) ON DELETE CASCADE,
			telegram_id  bigint NOT NULL,
			language     text NOT NULL,
			status       text NOT NULL DEFAULT 'pending',
			error        text NOT NULL DEFAULT '',
			updated_at   timestamptz,
			PRIMARY KEY (broadcast_id, telegram_id)
		);
		-- One row per day: the latest hourly snapshot of the dashboard counts. The bot's
		-- tables keep no history (users has no created_at), so this is where trends come from.
		CREATE TABLE IF NOT EXISTS admin_panel.daily_stats (
			day           date PRIMARY KEY,
			members       bigint NOT NULL,
			international bigint NOT NULL,
			active_groups int NOT NULL,
			pending_joins bigint NOT NULL,
			removals      bigint NOT NULL,
			updated_at    timestamptz NOT NULL
		);

		CREATE INDEX IF NOT EXISTS broadcast_recipients_pending ON admin_panel.broadcast_recipients (broadcast_id) WHERE status = 'pending';
	`)
	return err
}

// Token kinds.
const (
	KindLogin   = "login"
	KindSession = "session"
)

// ErrNoToken means the token is unknown, expired, of the wrong kind or already used.
var ErrNoToken = errors.New("no such token")

// PutToken stores a token hash.
func (s *Store) PutToken(ctx context.Context, hash, kind string, adminID int64, expires time.Time) error {
	_, err := s.Pool.Exec(ctx, `INSERT INTO admin_panel.tokens (hash, kind, admin_id, expires_at) VALUES ($1, $2, $3, $4)`,
		hash, kind, adminID, expires)
	return err
}

// TakeToken deletes a live token and returns its admin, in one statement: two concurrent
// callers cannot both get it.
func (s *Store) TakeToken(ctx context.Context, hash, kind string, now time.Time) (int64, error) {
	var id int64
	err := s.Pool.QueryRow(ctx, `DELETE FROM admin_panel.tokens WHERE hash = $1 AND kind = $2 AND expires_at > $3 RETURNING admin_id`,
		hash, kind, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoToken
	}
	return id, err
}

// TokenAdmin returns the admin of a live token without consuming it.
func (s *Store) TokenAdmin(ctx context.Context, hash, kind string, now time.Time) (int64, error) {
	var id int64
	err := s.Pool.QueryRow(ctx, `SELECT admin_id FROM admin_panel.tokens WHERE hash = $1 AND kind = $2 AND expires_at > $3`,
		hash, kind, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoToken
	}
	return id, err
}

// DeleteToken removes a token, if present.
func (s *Store) DeleteToken(ctx context.Context, hash string) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM admin_panel.tokens WHERE hash = $1`, hash)
	return err
}

// PurgeExpired removes expired tokens.
func (s *Store) PurgeExpired(ctx context.Context, now time.Time) error {
	_, err := s.Pool.Exec(ctx, `DELETE FROM admin_panel.tokens WHERE expires_at <= $1`, now)
	return err
}
