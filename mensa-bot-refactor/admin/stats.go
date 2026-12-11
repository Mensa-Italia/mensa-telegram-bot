package admin

import (
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/cleanup"
	"github.com/Mensa-Italia/mensa-telegram-bot/database"
)

// startedAt is when the process started, for the uptime figure.
var startedAt = time.Now()

// Stats is everything the dashboard shows. All of it is counts: no personal data.
type Stats struct {
	CollectedAt time.Time
	Uptime      time.Duration

	Members        int64 // every registered member: expired ones are removed by the sweep
	International  int64
	Italian        int64
	BotAdmins      int64
	Unsynced       int64 // groups never probed (groups_synced_at IS NULL)
	InNoGroup      int64 // probed, and in no known group
	Languages      []LanguageCount
	Groups         []GroupStat
	ActiveGroups   int
	LeftGroups     int
	PendingJoins   int64 // buffered join requests from unregistered users
	PendingUsers   int64 // distinct users behind them
	PendingRemind  int64 // of those requests, how many were already reminded
	OldestPending  *time.Time
	Removals       int64 // group kicks still owed after /elimina
	RemovalsFailed int64 // of those, how many have failed at least once

	SweepArmed    bool
	SweepInterval time.Duration
}

// LanguageCount is how many members use one language.
type LanguageCount struct {
	Language string
	N        int64
	Percent  float64
}

// GroupStat is one group with its member count. Group titles are not personal data.
type GroupStat struct {
	GroupID int64
	Title   string
	Status  string
	Members int64
}

// Collect reads the dashboard figures from the database.
func Collect() (Stats, error) {
	db := database.Get()
	s := Stats{
		CollectedAt:   now(),
		Uptime:        now().Sub(startedAt).Truncate(time.Second),
		SweepArmed:    cleanup.Armed(),
		SweepInterval: cleanup.Interval(),
	}

	var users struct {
		Total, International, Admins, Unsynced int64
	}
	if err := db.Raw(`SELECT count(*) AS total,
		count(*) FILTER (WHERE is_international) AS international,
		count(*) FILTER (WHERE is_bot_admin) AS admins,
		count(*) FILTER (WHERE groups_synced_at IS NULL) AS unsynced
		FROM users`).Scan(&users).Error; err != nil {
		return s, err
	}
	s.Members, s.International, s.BotAdmins, s.Unsynced = users.Total, users.International, users.Admins, users.Unsynced
	s.Italian = s.Members - s.International

	if err := db.Raw(`SELECT count(*) FROM users u
		WHERE u.groups_synced_at IS NOT NULL
		AND NOT EXISTS (SELECT 1 FROM groups_associations a WHERE a.user_id = u.telegram_id)`).
		Scan(&s.InNoGroup).Error; err != nil {
		return s, err
	}

	if err := db.Raw(`SELECT COALESCE(NULLIF(language, ''), ?) AS language, count(*) AS n
		FROM users GROUP BY 1 ORDER BY n DESC, language`, database.DefaultLanguage).
		Scan(&s.Languages).Error; err != nil {
		return s, err
	}
	for i := range s.Languages {
		if s.Members > 0 {
			s.Languages[i].Percent = float64(s.Languages[i].N) * 100 / float64(s.Members)
		}
	}

	if err := db.Raw(`SELECT g.group_id, g.title, g.status, count(a.user_id) AS members
		FROM groups g LEFT JOIN groups_associations a ON a.group_id = g.group_id
		GROUP BY g.group_id, g.title, g.status
		ORDER BY (g.status = ?) , members DESC, g.title`, database.GroupStatusLeft).
		Scan(&s.Groups).Error; err != nil {
		return s, err
	}
	for _, g := range s.Groups {
		if g.Status == database.GroupStatusLeft {
			s.LeftGroups++
		} else {
			s.ActiveGroups++
		}
	}

	var pending struct {
		Total, Users, Reminded int64
		Oldest                 *time.Time
	}
	if err := db.Raw(`SELECT count(*) AS total, count(DISTINCT user_id) AS users,
		count(*) FILTER (WHERE reminded_at IS NOT NULL) AS reminded, min(created_at) AS oldest
		FROM pending_join_requests`).Scan(&pending).Error; err != nil {
		return s, err
	}
	s.PendingJoins, s.PendingUsers, s.PendingRemind, s.OldestPending = pending.Total, pending.Users, pending.Reminded, pending.Oldest

	var removals struct{ Total, Failed int64 }
	if err := db.Raw(`SELECT count(*) AS total, count(*) FILTER (WHERE attempts > 0) AS failed
		FROM pending_removals`).Scan(&removals).Error; err != nil {
		return s, err
	}
	s.Removals, s.RemovalsFailed = removals.Total, removals.Failed

	return s, nil
}
