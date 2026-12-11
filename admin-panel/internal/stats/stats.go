// Package stats reads the dashboard figures from the bot's tables. Read-only, and counts
// only: no names, e-mails or member numbers ever leave this package.
package stats

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Stats is everything the dashboard shows.
type Stats struct {
	CollectedAt time.Time

	Members       int64 // every registered member: the bot's sweep removes expired ones
	International int64
	Italian       int64
	Unsynced      int64 // groups never probed (groups_synced_at IS NULL)
	InNoGroup     int64 // probed, and in no known group
	Languages     []LanguageCount

	Groups       []GroupStat
	ActiveGroups int
	LeftGroups   int

	PendingJoins  int64 // buffered join requests from unregistered users
	PendingUsers  int64 // distinct users behind them
	PendingRemind int64 // of those requests, how many were already reminded
	OldestPending *time.Time

	Removals       int64 // group kicks still owed after /elimina
	RemovalsFailed int64 // of those, how many have failed at least once
}

// LanguageCount is how many members use one language.
type LanguageCount struct {
	Language string
	N        int64
	Percent  float64
}

// GroupStat is one group and its member count. Group titles are not personal data.
type GroupStat struct {
	GroupID int64
	Title   string
	Status  string // the bot's standing: admin, member, left, or "" (unknown)
	Members int64
}

// defaultLanguage mirrors the bot's database.DefaultLanguage for rows with no language.
const defaultLanguage = "it"

// Collect reads every figure inside one read-only REPEATABLE READ transaction, so the
// numbers on screen are mutually consistent.
func Collect(ctx context.Context, pool *pgxpool.Pool, now time.Time) (Stats, error) {
	s := Stats{CollectedAt: now}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return s, err
	}
	defer tx.Rollback(ctx)

	if err := tx.QueryRow(ctx, `SELECT count(*),
		count(*) FILTER (WHERE is_international),
		count(*) FILTER (WHERE groups_synced_at IS NULL)
		FROM public.users`).Scan(&s.Members, &s.International, &s.Unsynced); err != nil {
		return s, err
	}
	s.Italian = s.Members - s.International

	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.users u
		WHERE u.groups_synced_at IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM public.groups_associations a WHERE a.user_id = u.telegram_id)`).
		Scan(&s.InNoGroup); err != nil {
		return s, err
	}

	rows, err := tx.Query(ctx, `SELECT COALESCE(NULLIF(language, ''), $1) AS lang, count(*) AS n
		FROM public.users GROUP BY 1 ORDER BY n DESC, lang`, defaultLanguage)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var l LanguageCount
		if err := rows.Scan(&l.Language, &l.N); err != nil {
			return s, err
		}
		if s.Members > 0 {
			l.Percent = float64(l.N) * 100 / float64(s.Members)
		}
		s.Languages = append(s.Languages, l)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}

	rows, err = tx.Query(ctx, `SELECT g.group_id, COALESCE(g.title, ''), g.status, count(a.user_id)
		FROM public.groups g LEFT JOIN public.groups_associations a ON a.group_id = g.group_id
		GROUP BY g.group_id, g.title, g.status
		ORDER BY (g.status = 'left'), count(a.user_id) DESC, g.title`)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var g GroupStat
		if err := rows.Scan(&g.GroupID, &g.Title, &g.Status, &g.Members); err != nil {
			return s, err
		}
		if g.Status == "left" {
			s.LeftGroups++
		} else {
			s.ActiveGroups++
		}
		s.Groups = append(s.Groups, g)
	}
	if err := rows.Err(); err != nil {
		return s, err
	}

	if err := tx.QueryRow(ctx, `SELECT count(*), count(DISTINCT user_id),
		count(*) FILTER (WHERE reminded_at IS NOT NULL), min(created_at)
		FROM public.pending_join_requests`).Scan(&s.PendingJoins, &s.PendingUsers, &s.PendingRemind, &s.OldestPending); err != nil {
		return s, err
	}

	if err := tx.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE attempts > 0)
		FROM public.pending_removals`).Scan(&s.Removals, &s.RemovalsFailed); err != nil {
		return s, err
	}

	return s, nil
}
