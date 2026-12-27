package stats_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/broadcast"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/members"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/stats"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/store"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/testpg"
	"github.com/Mensa-Italia/mensa-telegram-bot/admin-panel/internal/trends"
)

var ownerDSN string

func TestMain(m *testing.M) {
	dsn, stop, err := testpg.Start(context.Background())
	if err != nil {
		fmt.Fprintf(os.Stderr, "stats: no postgres (is Docker running?), DB tests will skip: %v\n", err)
		os.Exit(m.Run())
	}
	ownerDSN = dsn
	code := m.Run()
	stop()
	os.Exit(code)
}

func need(t *testing.T) {
	t.Helper()
	if ownerDSN == "" {
		t.Skip("no postgres available")
	}
}

// owner runs SQL as the bot's database owner, i.e. as the bot would.
func owner(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func reset(t *testing.T) {
	owner(t, `TRUNCATE public.users, public.groups, public.groups_associations, public.pending_join_requests, public.pending_removals, public.mtproto_sessions`)
}

// asPanelRole creates the production role with db/role.sql and returns its DSN.
func asPanelRole(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var exists bool
	conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'mensa_admin')`).Scan(&exists)
	if !exists {
		// As in production: the role exists before the panel first starts.
		if _, err := conn.Exec(ctx, `DROP SCHEMA IF EXISTS admin_panel CASCADE`); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(testpg.Root() + "/db/role.sql")
		if err != nil {
			t.Fatal(err)
		}
		sql := strings.ReplaceAll(string(raw), ":pw", "'panelpw'")
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("db/role.sql: %v", err)
		}
	}
	cfg, _ := pgx.ParseConfig(ownerDSN)
	return fmt.Sprintf("postgres://mensa_admin:panelpw@%s:%d/mensa?sslmode=disable", cfg.Host, cfg.Port)
}

func seed(t *testing.T) {
	reset(t)
	owner(t, `INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number, is_international, language, groups_synced_at) VALUES
		(1, 'a@mensa.it', 'A', 'A', 1, false, 'it', now()),
		(2, 'b@x.org',    'B', 'B', 2, true,  'en', now()),
		(3, 'c@mensa.it', 'C', 'C', 3, false, '',   NULL),
		(4, 'd@mensa.it', 'D', 'D', 4, false, 'de', now())`)
	owner(t, `INSERT INTO public.groups (group_id, status, title) VALUES (-100, 'admin', 'Roma'), (-200, 'left', 'Old'), (-300, '', NULL)`)
	owner(t, `INSERT INTO public.groups_associations (user_id, group_id) VALUES (1, -100), (2, -100), (3, -300)`)
	owner(t, `INSERT INTO public.pending_join_requests (user_id, group_id, created_at, reminded_at) VALUES (9, -100, now() - interval '2 hours', NULL), (9, -200, now(), now())`)
	owner(t, `INSERT INTO public.pending_removals (user_id, group_id, attempts) VALUES (8, -100, 2), (8, -200, 0)`)
}

func check(t *testing.T, s stats.Stats) {
	t.Helper()
	if s.Members != 4 || s.International != 1 || s.Italian != 3 {
		t.Fatalf("members: %+v", s)
	}
	if s.Unsynced != 1 || s.InNoGroup != 1 {
		t.Fatalf("sync: unsynced %d, in no group %d", s.Unsynced, s.InNoGroup)
	}
	if len(s.Languages) != 3 || s.Languages[0].Language != "it" || s.Languages[0].N != 2 || s.Languages[0].Percent != 50 {
		t.Fatalf("languages: %+v", s.Languages)
	}
	if s.ActiveGroups != 2 || s.LeftGroups != 1 || s.Groups[0].Title != "Roma" || s.Groups[0].Members != 2 || s.Groups[2].Status != "left" {
		t.Fatalf("groups: %+v", s.Groups)
	}
	if s.PendingJoins != 2 || s.PendingUsers != 1 || s.PendingRemind != 1 || s.OldestPending == nil {
		t.Fatalf("pending: %+v", s)
	}
	if s.Removals != 2 || s.RemovalsFailed != 1 {
		t.Fatalf("removals: %+v", s)
	}
}

func TestCollect(t *testing.T) {
	need(t)
	seed(t)
	st, err := store.Open(context.Background(), ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s, err := stats.Collect(context.Background(), st.Pool, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	check(t, s)
}

// The production role must be enough for everything the panel does...
func TestPanelRoleCanDoItsJob(t *testing.T) {
	need(t)
	seed(t)
	st, err := store.Open(context.Background(), asPanelRole(t))
	if err != nil {
		t.Fatalf("opening as the panel role: %v", err)
	}
	defer st.Close()
	s, err := stats.Collect(context.Background(), st.Pool, time.Now())
	if err != nil {
		t.Fatalf("collecting as the panel role: %v", err)
	}
	check(t, s)
	if err := st.PutToken(context.Background(), "h", store.KindLogin, 1, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("panel role cannot write its own tables: %v", err)
	}
}

// The production role must also be enough to run a broadcast.
func TestPanelRoleCanBroadcast(t *testing.T) {
	need(t)
	seed(t)
	st, err := store.Open(context.Background(), asPanelRole(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Pool.Exec(context.Background(), `TRUNCATE admin_panel.broadcasts CASCADE`); err != nil {
		t.Fatal(err)
	}
	a, err := broadcast.CountAudience(context.Background(), st.Pool)
	if err != nil || a.Total != 4 {
		t.Fatalf("audience as the panel role: %+v %v", a, err)
	}
	id, err := broadcast.Start(context.Background(), st.Pool, 1, broadcast.Texts{"it": "x"}, broadcast.FormatPlain)
	if err != nil {
		t.Fatalf("start as the panel role: %v", err)
	}
	if b, err := broadcast.Get(context.Background(), st.Pool, id); err != nil || b.Total != 4 {
		t.Fatalf("get as the panel role: %+v %v", b, err)
	}
}

// ...and to record the daily history.
func TestPanelRoleCanSnapshot(t *testing.T) {
	need(t)
	seed(t)
	st, err := store.Open(context.Background(), asPanelRole(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := trends.Snapshot(context.Background(), st.Pool, time.Now()); err != nil {
		t.Fatalf("snapshot as the panel role: %v", err)
	}
	pts, err := trends.History(context.Background(), st.Pool, time.Now(), 30)
	if err != nil || len(pts) != 1 || pts[0].Members != 4 {
		t.Fatalf("history as the panel role: %+v %v", pts, err)
	}
}

// ...and Postgres must refuse it everything else: the bot's secrets and any other write.
func TestPanelRoleCannotTouchTheBot(t *testing.T) {
	need(t)
	seed(t)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, asPanelRole(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, sql := range []string{
		`SELECT * FROM public.pending_removals`,
		`SELECT data FROM public.mtproto_sessions`,
		`SELECT * FROM public.user_preferences`,
		`UPDATE public.users SET language = 'en'`,
		`UPDATE public.pending_removals SET attempts = 0`,
		`INSERT INTO public.users (telegram_id, mensa_email, first_name, last_name, member_number, is_bot_admin) VALUES (99, 'x@mensa.it', 'x', 'x', 1, true)`,
		`DELETE FROM public.groups_associations`,
		`INSERT INTO public.groups (group_id) VALUES (1)`,
		`TRUNCATE public.pending_removals`,
		`ALTER TABLE public.users ADD COLUMN x int`,
		`CREATE TABLE public.intruder (id int)`,
		`DROP TABLE public.groups`,
	} {
		_, err := conn.Exec(ctx, sql)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" { // insufficient_privilege
			t.Errorf("%s: want insufficient_privilege, got %v", sql, err)
		}
	}
}

// Opening the panel (which runs its migrations) must leave the bot's schema exactly as it was.
func TestOpenLeavesTheBotSchemaAlone(t *testing.T) {
	need(t)
	snapshot := func() string {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, ownerDSN)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		rows, err := conn.Query(ctx, `SELECT table_name, column_name, data_type, COALESCE(column_default, ''), is_nullable
			FROM information_schema.columns WHERE table_schema = 'public' ORDER BY 1, 2`)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for rows.Next() {
			var a, c, d, e, f string
			rows.Scan(&a, &c, &d, &e, &f)
			fmt.Fprintln(&b, a, c, d, e, f)
		}
		return b.String()
	}
	before := snapshot()
	for i := 0; i < 2; i++ { // twice: migrations must be idempotent
		st, err := store.Open(context.Background(), ownerDSN)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
	if after := snapshot(); after != before {
		t.Fatalf("the panel changed the bot's schema:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestPoolIsCapped(t *testing.T) {
	need(t)
	st, err := store.Open(context.Background(), ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := st.Pool.Config().MaxConns; got != store.MaxConns {
		t.Fatalf("MaxConns %d", got)
	}
	var timeout string
	st.Pool.QueryRow(context.Background(), `SHOW statement_timeout`).Scan(&timeout)
	if timeout != "5s" {
		t.Fatalf("statement_timeout = %q", timeout)
	}
}

// ...and to add and remove a member.
func TestPanelRoleCanManageMembers(t *testing.T) {
	need(t)
	seed(t)
	ctx := context.Background()
	st, err := store.Open(ctx, asPanelRole(t))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := members.Member{TelegramID: 50, Email: "new@mensa.it", FirstName: "N", LastName: "N", MemberNumber: 50, Language: "it"}
	if err := members.Add(ctx, st.Pool, m); err != nil {
		t.Fatalf("add as the panel role: %v", err)
	}
	if got, err := members.Get(ctx, st.Pool, 50); err != nil || got.Email != m.Email {
		t.Fatalf("get as the panel role: %+v %v", got, err)
	}
	// Member 1 is in one group (seed).
	if n, err := members.Remove(ctx, st.Pool, 1); err != nil || n != 1 {
		t.Fatalf("remove as the panel role: %d %v", n, err)
	}
}
