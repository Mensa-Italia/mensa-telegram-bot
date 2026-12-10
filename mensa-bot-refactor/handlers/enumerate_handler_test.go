package handlers

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/mtproto"
	"github.com/gotd/td/tgerr"
)

// fakeEnumeration swaps MTProto for a fixed answer per group: a member list, or an error.
func fakeEnumeration(t *testing.T, lists map[int64][]mtproto.Member, errs map[int64]error) *[]int64 {
	t.Helper()
	var asked []int64
	origEnum, origConf, origDelay := enumerateMembers, mtprotoConfigured, enumerateGroupDelay
	enumerateMembers = func(_ context.Context, groupID int64) ([]mtproto.Member, error) {
		asked = append(asked, groupID)
		if err := errs[groupID]; err != nil {
			return nil, err
		}
		return lists[groupID], nil
	}
	mtprotoConfigured = func() bool { return true }
	enumerateGroupDelay = 0
	t.Cleanup(func() { enumerateMembers, mtprotoConfigured, enumerateGroupDelay = origEnum, origConf, origDelay })
	return &asked
}

func inGroup(t *testing.T, userID, groupID int64) bool {
	t.Helper()
	assocs, err := database.NewGroupAssociationRepository().GetUserGroups(userID)
	if err != nil {
		t.Fatalf("associations of %d: %v", userID, err)
	}
	for _, a := range assocs {
		if a.GroupID == groupID {
			return true
		}
	}
	return false
}

func lastAdminReply(t *testing.T) string {
	t.Helper()
	a := adminAlerts()
	if len(a) == 0 {
		t.Fatal("the admin got no reply")
	}
	return a[len(a)-1].Text
}

// /enumerate with no argument reads every admin group, links the registered members it finds,
// counts the rest, and says why a non-admin group was skipped.
func TestEnumerateCommandReadsAdminGroups(t *testing.T) {
	setupGroupTests(t)
	repo := database.NewGroupRepository()
	_ = repo.SetStatus(grpA, database.GroupStatusAdmin, "Mensa Toscana")
	_ = repo.SetStatus(grpB, database.GroupStatusMember, "Mensa Lazio")
	_ = repo.SetStatus(grpC, database.GroupStatusLeft, "Gone")
	addMember(t, 720001) // registered, already in grpA but unknown to the bot

	asked := fakeEnumeration(t, map[int64][]mtproto.Member{
		grpA: {
			{UserID: 720001},
			{UserID: 720002},              // not registered
			{UserID: 720003, IsBot: true}, // never counted
			{UserID: 720004, IsAdmin: true},
		},
	}, nil)

	EnumerateCommandHandler(context.Background(), nil, privateCommand(grpAlertAdmin, "/enumerate"))

	if len(*asked) != 1 || (*asked)[0] != grpA {
		t.Fatalf("want only the admin group read, got %v", *asked)
	}
	if !inGroup(t, 720001, grpA) {
		t.Fatal("the registered member should now be recorded in the group")
	}
	reply := lastAdminReply(t)
	for _, want := range []string{
		"1 group(s) read", "1 skipped", "Registered members linked: <b>1</b> · not registered: <b>2</b>",
		"✅ <b>Mensa Toscana</b> · 4 members · 1 linked · 2 not registered",
		"⏭ <b>Mensa Lazio</b> · the bot is not admin here",
	} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply %q is missing %q", reply, want)
		}
	}
	if strings.Contains(reply, "Gone") {
		t.Fatal("a group the bot left must not be listed")
	}
}

// A failure in one group is reported with something a human can act on, and does not stop
// the others.
func TestEnumerateCommandReportsFailures(t *testing.T) {
	setupGroupTests(t)
	repo := database.NewGroupRepository()
	_ = repo.SetStatus(grpA, database.GroupStatusAdmin, "Hidden")
	_ = repo.SetStatus(grpB, database.GroupStatusAdmin, "Fine")
	addMember(t, 720011)

	fakeEnumeration(t,
		map[int64][]mtproto.Member{grpB: {{UserID: 720011}}},
		map[int64]error{grpA: fmt.Errorf("preflight: %w", mtproto.ErrParticipantsHidden)},
	)

	EnumerateCommandHandler(context.Background(), nil, privateCommand(grpAlertAdmin, "/enumerate"))

	reply := lastAdminReply(t)
	for _, want := range []string{"1 group(s) read · 1 failed", "❌ <b>Hidden</b> · the member list is hidden", "✅ <b>Fine</b>"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply %q is missing %q", reply, want)
		}
	}
	if !inGroup(t, 720011, grpB) {
		t.Fatal("the healthy group should still have been read")
	}
}

// /enumerate <id> reads just that group, even one the database has never seen.
func TestEnumerateCommandOneGroup(t *testing.T) {
	setupGroupTests(t)
	_ = database.NewGroupRepository().SetStatus(grpA, database.GroupStatusAdmin, "A")
	asked := fakeEnumeration(t, nil, nil)

	EnumerateCommandHandler(context.Background(), nil, privateCommand(grpAlertAdmin, fmt.Sprintf("/enumerate %d", grpC)))

	if len(*asked) != 1 || (*asked)[0] != grpC {
		t.Fatalf("want only %d read, got %v", grpC, *asked)
	}

	EnumerateCommandHandler(context.Background(), nil, privateCommand(grpAlertAdmin, "/enumerate 12345"))
	if !strings.Contains(lastAdminReply(t), "is not a group id") {
		t.Fatalf("a positive id should be refused, got %q", lastAdminReply(t))
	}
	if len(*asked) != 1 {
		t.Fatal("a refused id must not be read")
	}
}

func TestEnumerateCommandWithoutMTProto(t *testing.T) {
	setupGroupTests(t)
	fakeEnumeration(t, nil, nil)
	mtprotoConfigured = func() bool { return false }

	EnumerateCommandHandler(context.Background(), nil, privateCommand(grpAlertAdmin, "/enumerate"))

	if !strings.Contains(lastAdminReply(t), "MTProto is not configured") {
		t.Fatalf("got %q", lastAdminReply(t))
	}
}

func TestEnumerateCommandIgnoresNonAdmins(t *testing.T) {
	setupGroupTests(t)
	addMember(t, 720021)
	asked := fakeEnumeration(t, nil, nil)

	EnumerateCommandHandler(context.Background(), nil, privateCommand(720021, "/enumerate"))

	if n := len(fakeTG.Calls("")); n != 0 || len(*asked) != 0 {
		t.Fatalf("a non-admin must get no reply and read nothing: %d call(s), asked %v", n, *asked)
	}
}

// A FLOOD_WAIT stops the run: the next groups are not tried, because each try would only
// extend the wait, and the reply says how long to wait.
func TestEnumerateCommandStopsOnFloodWait(t *testing.T) {
	setupGroupTests(t)
	repo := database.NewGroupRepository()
	_ = repo.SetStatus(grpA, database.GroupStatusAdmin, "First")
	_ = repo.SetStatus(grpB, database.GroupStatusAdmin, "Second")

	flood := fmt.Errorf("%w: %w", mtproto.ErrFloodWait, &tgerr.Error{Code: 420, Type: "FLOOD_WAIT", Argument: 1964})
	asked := fakeEnumeration(t, nil, map[int64]error{grpA: flood, grpB: flood})

	EnumerateCommandHandler(context.Background(), nil, privateCommand(grpAlertAdmin, "/enumerate"))

	if len(*asked) != 1 {
		t.Fatalf("want one try before stopping, got %v", *asked)
	}
	reply := lastAdminReply(t)
	for _, want := range []string{"Telegram asked to wait 33m0s", "not tried"} {
		if !strings.Contains(reply, want) {
			t.Fatalf("reply %q is missing %q", reply, want)
		}
	}
}
