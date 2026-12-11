package handlers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/internal/testtg"
	"github.com/Mensa-Italia/mensa-telegram-bot/model"
)

func TestIsStaleJoinRequestError(t *testing.T) {
	for _, s := range []string{"HIDE_REQUESTER_MISSING", "Bad Request: USER_ALREADY_PARTICIPANT"} {
		if !isStaleJoinRequestError(errors.New(s)) {
			t.Errorf("%q should be stale", s)
		}
	}
	for _, e := range []error{nil, errors.New("Internal Server Error"), errors.New("chat not found")} {
		if isStaleJoinRequestError(e) {
			t.Errorf("%v must not be stale", e)
		}
	}
}

func TestJoinScanInterval(t *testing.T) {
	t.Setenv("JOIN_SCAN_INTERVAL_MINUTES", "")
	if d, ok := JoinScanInterval(); !ok || d != time.Hour {
		t.Fatalf("default: %v %v", d, ok)
	}
	t.Setenv("JOIN_SCAN_INTERVAL_MINUTES", "0")
	if _, ok := JoinScanInterval(); ok {
		t.Fatal("0 must disable")
	}
	t.Setenv("JOIN_SCAN_INTERVAL_MINUTES", "15")
	if d, ok := JoinScanInterval(); !ok || d != 15*time.Minute {
		t.Fatalf("15: %v %v", d, ok)
	}
}

func TestFormatJoinRequests(t *testing.T) {
	now := time.Now()
	if !strings.Contains(FormatJoinRequests(nil, nil, nil, now), "No hanging") {
		t.Fatal("empty case")
	}
	rows := []database.PendingJoinRequest{
		{UserID: 1, GroupID: -10, CreatedAt: now.Add(-72 * time.Hour)},
		{UserID: 2, GroupID: -10, CreatedAt: now.Add(-2 * time.Hour)},
		{UserID: 3, GroupID: -20, CreatedAt: now.Add(-5 * time.Hour)},
	}
	out := FormatJoinRequests(rows, map[int64]bool{1: true}, map[int64]string{-10: "Roma <1>"}, now)
	for _, want := range []string{"3 hanging", "Roma &lt;1&gt;", "2 request(s) · oldest 3d · 1 registered · 1 not", "(no title recorded)"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func setupScan(t *testing.T) {
	t.Helper()
	setupDelete(t)
	t.Cleanup(func() { model.Drafts.Delete(910008) })
}

func addJoinRow(t *testing.T, userID, groupID int64, age time.Duration, remindedAt *time.Time) {
	t.Helper()
	row := database.PendingJoinRequest{UserID: userID, GroupID: groupID, CreatedAt: time.Now().Add(-age), RemindedAt: remindedAt}
	if err := database.Get().Create(&row).Error; err != nil {
		t.Fatal(err)
	}
}

func joinRow(t *testing.T, userID, groupID int64) *database.PendingJoinRequest {
	t.Helper()
	var rows []database.PendingJoinRequest
	database.Get().Where("user_id = ? AND group_id = ?", userID, groupID).Find(&rows)
	if len(rows) == 0 {
		return nil
	}
	return &rows[0]
}

func registerUser(t *testing.T, id int64) {
	t.Helper()
	u := &database.User{TelegramID: id, MensaEmail: "scan@mensa.it", FirstName: "S", LastName: "C", MemberNumber: id, Language: "it"}
	if err := database.NewUserRepository().Create(u); err != nil {
		t.Fatal(err)
	}
}

func TestJoinScanApprovesRegisteredUser(t *testing.T) {
	setupScan(t)
	registerUser(t, 910001)
	addJoinRow(t, 910001, -1009100, time.Hour, nil)

	r := RunJoinScan(context.Background())

	if r.Scanned != 1 || r.Approved != 1 {
		t.Fatalf("report: %+v", r)
	}
	if !fakeTG.Called("approveChatJoinRequest", -1009100, 910001) {
		t.Fatal("the request should have been approved on Telegram")
	}
	if joinRow(t, 910001, -1009100) != nil {
		t.Fatal("an approved row must be consumed")
	}
	var n int64
	database.Get().Model(&database.GroupAssociation{}).Where("user_id = ? AND group_id = ?", 910001, -1009100).Count(&n)
	if n != 1 {
		t.Fatal("the group association must be written")
	}
}

func TestJoinScanDeletesStaleRow(t *testing.T) {
	setupScan(t)
	registerUser(t, 910002)
	addJoinRow(t, 910002, -1009101, time.Hour, nil)
	fakeTG.Fail("approveChatJoinRequest", -1009101, 910002,
		&testtg.APIError{Code: 400, Description: "Bad Request: HIDE_REQUESTER_MISSING"})

	r := RunJoinScan(context.Background())

	if r.StaleDeleted != 1 || r.Failed != 0 || r.Approved != 0 {
		t.Fatalf("report: %+v", r)
	}
	if joinRow(t, 910002, -1009101) != nil {
		t.Fatal("stale row must be deleted")
	}
}

func TestJoinScanKeepsRowOnOtherErrors(t *testing.T) {
	setupScan(t)
	registerUser(t, 910003)
	addJoinRow(t, 910003, -1009102, time.Hour, nil)
	fakeTG.Fail("approveChatJoinRequest", -1009102, 910003, testtg.ErrTransient)

	r := RunJoinScan(context.Background())

	if r.Failed != 1 || r.StaleDeleted != 0 {
		t.Fatalf("report: %+v", r)
	}
	if joinRow(t, 910003, -1009102) == nil {
		t.Fatal("a transient failure must keep the row for the next pass")
	}
}

func TestJoinScanRemindsOnceAndDedupesPerUser(t *testing.T) {
	setupScan(t)
	addJoinRow(t, 910004, -1009103, 30*time.Hour, nil)
	addJoinRow(t, 910004, -1009104, 48*time.Hour, nil)

	r := RunJoinScan(context.Background())
	if r.Reminded != 1 {
		t.Fatalf("one DM per user, got %+v", r)
	}
	if got := len(fakeTG.Calls("sendMessage")); got != 1 {
		t.Fatalf("sendMessage calls = %d", got)
	}
	for _, g := range []int64{-1009103, -1009104} {
		if row := joinRow(t, 910004, g); row == nil || row.RemindedAt == nil {
			t.Fatalf("group %d: row must be kept and stamped: %+v", g, row)
		}
	}
	if text := fakeTG.Calls("sendMessage")[0].Text; strings.Contains(text, "{name}") {
		t.Fatalf("raw placeholder leaked: %q", text)
	}

	// Second pass: nothing more is sent.
	fakeTG.Reset()
	r = RunJoinScan(context.Background())
	if r.Reminded != 0 || len(fakeTG.Calls("sendMessage")) != 0 {
		t.Fatalf("never remind twice: %+v", r)
	}
}

func TestJoinScanReminderFailureStillStamps(t *testing.T) {
	setupScan(t)
	addJoinRow(t, 910005, -1009105, 30*time.Hour, nil)
	fakeTG.Fail("sendMessage", 910005, 0, &testtg.APIError{Code: 403, Description: "Forbidden: bot can't initiate conversation with a user"})

	r := RunJoinScan(context.Background())

	if r.RemindFailed != 1 || r.Reminded != 0 {
		t.Fatalf("report: %+v", r)
	}
	if row := joinRow(t, 910005, -1009105); row == nil || row.RemindedAt == nil {
		t.Fatalf("a failed DM must still stamp reminded_at: %+v", row)
	}
}

func TestJoinScanSkipsTooYoungTooOldAndDrafts(t *testing.T) {
	setupScan(t)
	addJoinRow(t, 910006, -1009106, 2*time.Hour, nil)    // too young
	addJoinRow(t, 910007, -1009107, 8*24*time.Hour, nil) // too old: untouched, not deleted
	addJoinRow(t, 910008, -1009108, 30*time.Hour, nil)   // live registration draft
	model.Drafts.Set(910008, &model.ProfileDraft{})

	r := RunJoinScan(context.Background())

	if r.Scanned != 3 || r.Reminded != 0 || r.RemindFailed != 0 {
		t.Fatalf("report: %+v", r)
	}
	if len(fakeTG.Calls("sendMessage")) != 0 {
		t.Fatal("no DM expected")
	}
	for _, c := range [][2]int64{{910006, -1009106}, {910007, -1009107}, {910008, -1009108}} {
		if row := joinRow(t, c[0], c[1]); row == nil || row.RemindedAt != nil {
			t.Fatalf("row %v must be untouched: %+v", c, row)
		}
	}
}
