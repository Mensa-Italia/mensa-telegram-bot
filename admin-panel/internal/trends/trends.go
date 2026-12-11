// Package trends keeps a daily history of the dashboard counts.
//
// The bot's tables only hold the present (users has no created_at), and the panel must not
// change them. So the panel snapshots the counts itself: every hour it upserts today's row
// in admin_panel.daily_stats, so each day ends up with its last snapshot. History starts the
// day the panel is first deployed.
package trends

import (
	"context"
	"log/slog"
	"time"
	_ "time/tzdata" // the day boundary must not depend on the image shipping zoneinfo

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/stats"
)

// Interval is how often a snapshot is taken.
const Interval = time.Hour

// Location is the day boundary: Italian time, so "a day" is what the admins think it is.
var Location = mustLoad("Europe/Rome")

func mustLoad(name string) *time.Location {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC
	}
	return loc
}

// Snapshot upserts today's counts.
func Snapshot(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	s, err := stats.Collect(ctx, pool, now)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `INSERT INTO admin_panel.daily_stats
		(day, members, international, active_groups, pending_joins, removals, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (day) DO UPDATE SET members = EXCLUDED.members, international = EXCLUDED.international,
			active_groups = EXCLUDED.active_groups, pending_joins = EXCLUDED.pending_joins,
			removals = EXCLUDED.removals, updated_at = EXCLUDED.updated_at`,
		Day(now), s.Members, s.International, s.ActiveGroups, s.PendingJoins, s.Removals, now)
	return err
}

// Day is the calendar day of t in Location, as a UTC midnight (how pgx maps a date).
func Day(t time.Time) time.Time {
	y, m, d := t.In(Location).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Run snapshots at start and then every Interval, until ctx is cancelled.
func Run(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) {
	tick := time.NewTicker(Interval)
	defer tick.Stop()
	for {
		if err := Snapshot(ctx, pool, time.Now()); err != nil && ctx.Err() == nil {
			log.Error("trends: snapshot failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Point is one day.
type Point struct {
	Day           time.Time
	Members       int64
	International int64
	ActiveGroups  int64
	PendingJoins  int64
	Removals      int64
}

// History returns the last `days` days that have a snapshot, oldest first.
func History(ctx context.Context, pool *pgxpool.Pool, now time.Time, days int) ([]Point, error) {
	rows, err := pool.Query(ctx, `SELECT day, members, international, active_groups, pending_joins, removals
		FROM admin_panel.daily_stats WHERE day > $1 ORDER BY day`, Day(now).AddDate(0, 0, -days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Point
	for rows.Next() {
		var p Point
		if err := rows.Scan(&p.Day, &p.Members, &p.International, &p.ActiveGroups, &p.PendingJoins, &p.Removals); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
