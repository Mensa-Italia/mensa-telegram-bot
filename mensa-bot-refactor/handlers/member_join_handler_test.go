package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"

	"github.com/Mensa-Italia/mensa-telegram-bot/internal/testtg"
)

const (
	joinGroup    int64 = -1006000000001
	joinUser     int64 = 710001
	joinAddedBy  int64 = 710099
	joinRegister int64 = 710002
)

func memberOf(userID int64) models.ChatMember {
	return models.ChatMember{Type: models.ChatMemberTypeMember, Member: &models.ChatMemberMember{User: &models.User{ID: userID, FirstName: "Nuovo"}}}
}

func leftOf(userID int64) models.ChatMember {
	return models.ChatMember{Type: models.ChatMemberTypeLeft, Left: &models.ChatMemberLeft{User: &models.User{ID: userID}}}
}

// joinUpdate is userID entering joinGroup, done by from (from == userID when they joined
// on their own).
func joinUpdate(userID, from int64) *models.Update {
	return &models.Update{ChatMember: &models.ChatMemberUpdated{
		Chat:          models.Chat{ID: joinGroup, Type: models.ChatTypeSupergroup, Title: "Gruppo 2"},
		From:          models.User{ID: from, FirstName: "Chi"},
		OldChatMember: leftOf(userID),
		NewChatMember: memberOf(userID),
	}}
}

func setupJoinGate(t *testing.T, mode string) {
	t.Helper()
	setupGroupTests(t)
	t.Setenv("JOIN_GATE_MODE", mode)
}

func dmSentTo(userID int64) bool {
	for _, c := range fakeTG.Calls("sendMessage") {
		if c.ChatID == userID {
			return true
		}
	}
	return false
}

func TestJoinGateEnforceRemovesUnregisteredUser(t *testing.T) {
	setupJoinGate(t, "enforce")

	// Added by someone else: the same policy as joining on their own.
	ChatMemberHandler(context.Background(), nil, joinUpdate(joinUser, joinAddedBy))

	if !fakeTG.Kicked(joinGroup, joinUser) {
		t.Fatal("an unregistered user must be removed")
	}
	if !dmSentTo(joinUser) {
		t.Fatal("the removed user should be invited to register")
	}
	if len(adminAlerts()) != 0 {
		t.Fatal("a successful removal needs no alert")
	}
}

func TestJoinGateEnforceAlertsWhenRemovalFails(t *testing.T) {
	setupJoinGate(t, "enforce")
	fakeTG.Fail("banChatMember", joinGroup, joinUser, &testtg.APIError{Code: 400, Description: "Bad Request: not enough rights to restrict/unrestrict chat member"})

	ChatMemberHandler(context.Background(), nil, joinUpdate(joinUser, joinUser))

	alerts := adminAlerts()
	if len(alerts) != 1 || !strings.Contains(alerts[0].Text, "Could not remove") {
		t.Fatalf("want one failure alert, got %+v", alerts)
	}
	if dmSentTo(joinUser) {
		t.Fatal("no DM when the user is still in the group")
	}
}

func TestJoinGateReportIsTheDefault(t *testing.T) {
	setupJoinGate(t, "")

	ChatMemberHandler(context.Background(), nil, joinUpdate(joinUser, joinUser))

	if len(fakeTG.Calls("banChatMember")) != 0 {
		t.Fatal("report mode must not remove anyone")
	}
	alerts := adminAlerts()
	if len(alerts) != 1 || !strings.Contains(alerts[0].Text, "Unregistered user in <b>Gruppo 2</b>") {
		t.Fatalf("want one report alert, got %+v", alerts)
	}
}

func TestJoinGateRecordsRegisteredMember(t *testing.T) {
	setupJoinGate(t, "enforce")
	addMember(t, joinRegister)

	ChatMemberHandler(context.Background(), nil, joinUpdate(joinRegister, joinAddedBy))

	if len(fakeTG.Calls("banChatMember")) != 0 {
		t.Fatal("a registered member must stay")
	}
	if assocCount(t, joinRegister) != 1 {
		t.Fatal("the group association should be recorded")
	}
}

func TestJoinGateIgnoresOtherUpdates(t *testing.T) {
	setupJoinGate(t, "enforce")

	viaRequest := joinUpdate(joinUser, joinUser)
	viaRequest.ChatMember.ViaJoinRequest = true

	stillIn := joinUpdate(joinUser, joinUser)
	stillIn.ChatMember.OldChatMember = models.ChatMember{Type: models.ChatMemberTypeRestricted,
		Restricted: &models.ChatMemberRestricted{User: &models.User{ID: joinUser}, IsMember: true}}

	leaving := joinUpdate(joinUser, joinUser)
	leaving.ChatMember.OldChatMember, leaving.ChatMember.NewChatMember = memberOf(joinUser), leftOf(joinUser)

	bot := joinUpdate(joinUser, joinUser)
	bot.ChatMember.NewChatMember.Member.User.IsBot = true

	madeAdmin := joinUpdate(joinUser, joinAddedBy)
	madeAdmin.ChatMember.NewChatMember = models.ChatMember{Type: models.ChatMemberTypeAdministrator,
		Administrator: &models.ChatMemberAdministrator{User: models.User{ID: joinUser}}}

	for name, u := range map[string]*models.Update{
		"via join request": viaRequest, "was already in": stillIn, "leaving": leaving,
		"a bot": bot, "added as admin": madeAdmin,
	} {
		ChatMemberHandler(context.Background(), nil, u)
		if len(fakeTG.Calls("")) != 0 {
			t.Fatalf("%s: the gate should do nothing, got %+v", name, fakeTG.Calls(""))
		}
	}

	t.Setenv("JOIN_GATE_MODE", "off")
	ChatMemberHandler(context.Background(), nil, joinUpdate(joinUser, joinUser))
	if len(fakeTG.Calls("")) != 0 {
		t.Fatal("off must do nothing")
	}
}

func TestJoinGateModeDefaultsToReport(t *testing.T) {
	for raw, want := range map[string]string{
		"": "report", "enforce": "enforce", " ENFORCE ": "enforce", "off": "off", "enforced": "report",
	} {
		t.Setenv("JOIN_GATE_MODE", raw)
		if got := joinGateMode(); got != want {
			t.Fatalf("JOIN_GATE_MODE=%q: got %q, want %q", raw, got, want)
		}
	}
}

func TestJoinGateAppliesToChannels(t *testing.T) {
	setupJoinGate(t, "enforce")

	u := joinUpdate(joinUser, joinUser)
	u.ChatMember.Chat.Type = models.ChatTypeChannel
	if !MatchChatMember(u) {
		t.Fatal("a channel must match the join gate")
	}
	ChatMemberHandler(context.Background(), nil, u)

	if !fakeTG.Kicked(joinGroup, joinUser) {
		t.Fatal("an unregistered subscriber must be removed from the channel")
	}
}
