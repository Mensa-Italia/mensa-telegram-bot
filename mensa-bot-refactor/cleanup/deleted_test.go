package cleanup

import (
	"context"
	"errors"
	"testing"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/mtproto"
)

// fakeMembers replaces MTProto with a fixed member list per group. A group that is not in
// the map cannot be read.
func fakeMembers(t *testing.T, groups map[int64][]mtproto.Member) {
	t.Helper()
	oldList, oldConfigured := enumerate, enumerateConfigured
	t.Cleanup(func() { enumerate, enumerateConfigured = oldList, oldConfigured })
	enumerateConfigured = func() bool { return true }
	enumerate = func(_ context.Context, id int64) ([]mtproto.Member, error) {
		m, ok := groups[id]
		if !ok {
			return nil, errors.New("unreadable")
		}
		return m, nil
	}
}

func pendingFor(t *testing.T, userID int64) int64 {
	t.Helper()
	var n int64
	database.Get().Model(&database.PendingRemoval{}).Where("user_id = ?", userID).Count(&n)
	return n
}

func TestDeletedAccountsAreRemovedAndQueued(t *testing.T) {
	armDestructive(t, nil)
	insertUser(t, 600001, 101, international())
	insertUser(t, 600002, 102)
	insertAssoc(t, 600001, groupA)
	insertAssoc(t, 600001, groupB) // groupB cannot be read: the association still counts
	insertAssoc(t, 600002, groupA)
	fakeMembers(t, map[int64][]mtproto.Member{
		groupA: {{UserID: 600001, Deleted: true}, {UserID: 600002}, {UserID: 999, Deleted: true}},
	})

	report, err := SweepDeletedAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if report.Found != 1 || report.Removed != 1 || report.UnreadGroups != 1 {
		t.Fatalf("unexpected report: %+v", report)
	}
	if userExists(t, 600001) || !userExists(t, 600002) {
		t.Fatal("only the deleted account's row should go")
	}
	if n := pendingFor(t, 600001); n != 2 {
		t.Fatalf("pending removals: %d, want one per group", n)
	}
	if pendingFor(t, 999) != 0 {
		t.Fatal("an unregistered deleted account is not ours to remove")
	}
}

// Neither the dry run nor the absolute cap holds a deleted account back.
func TestDeletedAccountSweepIgnoresDryRunAndAbsoluteCap(t *testing.T) {
	armDestructive(t, nil)
	t.Setenv("CLEANUP_DRY_RUN", "true")
	t.Setenv("CLEANUP_MAX_DELETIONS", "1")
	insertUser(t, 600001, 101)
	insertUser(t, 600002, 102)
	insertAssoc(t, 600001, groupA)
	insertAssoc(t, 600002, groupA)
	fakeMembers(t, map[int64][]mtproto.Member{
		groupA: {{UserID: 600001, Deleted: true}, {UserID: 600002, Deleted: true}},
	})

	report, err := SweepDeletedAccounts(context.Background())
	if err != nil || report.Removed != 2 {
		t.Fatalf("unexpected: %+v %v", report, err)
	}
	if userExists(t, 600001) || userExists(t, 600002) {
		t.Fatal("both deleted accounts should be gone")
	}
}

func TestDeletedAccountSweepBreaker(t *testing.T) {
	armDestructive(t, nil)
	t.Setenv("CLEANUP_FRACTION_MIN_MEMBERS", "2")
	insertUser(t, 600001, 101)
	insertUser(t, 600002, 102)
	insertAssoc(t, 600001, groupA)
	insertAssoc(t, 600002, groupA)
	fakeMembers(t, map[int64][]mtproto.Member{
		groupA: {{UserID: 600001, Deleted: true}, {UserID: 600002, Deleted: true}},
	})

	report, err := SweepDeletedAccounts(context.Background())
	if !errors.Is(err, ErrCircuitBreaker) || !report.BreakerTripped {
		t.Fatalf("unexpected: %+v %v", report, err)
	}
	if !userExists(t, 600001) || !userExists(t, 600002) {
		t.Fatal("nobody may be removed when the breaker trips")
	}
}
