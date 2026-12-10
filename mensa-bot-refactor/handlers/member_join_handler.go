package handlers

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Mensa-Italia/mensa-telegram-bot/alert"
	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
	"github.com/Mensa-Italia/mensa-telegram-bot/membership"
	tb "github.com/Mensa-Italia/mensa-telegram-bot/telegram_bot"
	"github.com/Mensa-Italia/mensa-telegram-bot/tolgee"
)

// The join gate covers every way into a group that is NOT a join request: added by someone,
// an invite link without approval, a public username, a chat folder, a Telegram community.
// Join requests already go through ChatJoinRequestHandler; everything else used to get in
// unseen, and the cleanup sweep never looked at them because it only knows associated members.
//
// The policy has no exceptions: no profile, no entry. Who added the user does not matter.

// Join gate modes, set with JOIN_GATE_MODE.
const (
	joinGateOff     = "off"     // ignore chat_member updates
	joinGateReport  = "report"  // associate registered users, report unregistered ones to the admins
	joinGateEnforce = "enforce" // associate registered users, remove unregistered ones
)

// joinGateMode reads JOIN_GATE_MODE. Unset or unknown means report: a typo must never arm it.
func joinGateMode() string {
	raw := strings.TrimSpace(strings.ToLower(os.Getenv("JOIN_GATE_MODE")))
	switch raw {
	case joinGateOff, joinGateReport, joinGateEnforce:
		return raw
	case "":
		return joinGateReport
	default:
		logger.Warn("JOIN_GATE_MODE is not off, report or enforce: using report", map[string]interface{}{"value": raw})
		return joinGateReport
	}
}

// MatchChatMember is the match predicate for ChatMemberHandler. Telegram sends chat_member
// only for chats where the bot is an admin, and only if allowed_updates asks for it.
func MatchChatMember(update *models.Update) bool {
	if update == nil || update.ChatMember == nil {
		return false
	}
	t := update.ChatMember.Chat.Type
	return t == models.ChatTypeGroup || t == models.ChatTypeSupergroup
}

// joinedUser returns who entered the chat, or nil if the update is not someone entering it
// as a plain member. Admins and owners are left alone: whoever made them admin meant it, and
// Telegram does not let the bot kick an owner anyway.
func joinedUser(cm *models.ChatMemberUpdated) *models.User {
	if memberIsInGroup(&cm.OldChatMember) || !memberIsInGroup(&cm.NewChatMember) {
		return nil
	}
	switch cm.NewChatMember.Type {
	case models.ChatMemberTypeMember:
		if cm.NewChatMember.Member != nil {
			return cm.NewChatMember.Member.User
		}
	case models.ChatMemberTypeRestricted:
		if cm.NewChatMember.Restricted != nil {
			return cm.NewChatMember.Restricted.User
		}
	}
	return nil
}

// joinRoute describes how the user got in, for logs and alerts.
func joinRoute(cm *models.ChatMemberUpdated, userID int64) string {
	switch {
	case cm.ViaChatFolderInviteLink:
		return "chat folder link"
	case cm.InviteLink != nil:
		return "invite link without approval"
	case cm.From.ID != userID:
		return "added by another user"
	default:
		return "joined directly (public username or community)"
	}
}

// joinRouteHTML is joinRoute for an admin message, naming who added the user.
func joinRouteHTML(cm *models.ChatMemberUpdated, userID int64) string {
	if !cm.ViaChatFolderInviteLink && cm.InviteLink == nil && cm.From.ID != userID {
		return "added by " + userLabel(cm.From)
	}
	return tolgee.EscapeHTML(joinRoute(cm, userID))
}

// ChatMemberHandler applies the join gate to someone entering a group.
//
//   - registered user   -> the group association is recorded, as a join request would.
//   - unregistered user -> report: the admins are told. enforce: removed (ban + unban, so they
//     can come back once registered) and invited by DM to create a profile.
//   - lookup failed     -> nothing happens: nobody is removed on a guess.
func ChatMemberHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	if !MatchChatMember(update) {
		return
	}
	cm := update.ChatMember
	user := joinedUser(cm)
	if user == nil || user.IsBot {
		return
	}
	// Approved join requests also produce a chat_member update; ChatJoinRequestHandler (or
	// /approva) has already recorded those.
	if cm.ViaJoinRequest {
		return
	}
	mode := joinGateMode()
	if mode == joinGateOff {
		return
	}

	groupID := cm.Chat.ID
	route := joinRoute(cm, user.ID)
	fields := map[string]interface{}{
		"user_id":  user.ID,
		"group_id": groupID,
		"from_id":  cm.From.ID,
		"route":    route,
		"mode":     mode,
	}

	registered, err := database.NewUserRepository().GetByID(user.ID)
	if err != nil {
		fields["error"] = err.Error()
		logger.Error("join gate: could not look up the user, leaving them in", fields)
		return
	}

	if registered != nil {
		if err := database.NewGroupAssociationRepository().Register(user.ID, groupID); err != nil {
			fields["error"] = err.Error()
			logger.Error("join gate: could not record the group association", fields)
			return
		}
		logger.Info("join gate: registered member joined, association recorded", fields)
		return
	}

	group := groupLabel(groupID, cm.Chat.Title)
	who := userLabel(*user)
	how := joinRouteHTML(cm, user.ID)

	if mode == joinGateReport {
		logger.Warn("join gate (report): unregistered user joined, not removed", fields)
		alert.Admins(ctx, fmt.Sprintf("👀 <b>Unregistered user in %s</b>: %s (%s).\n\n"+
			"JOIN_GATE_MODE=report, so they were left in. With enforce they would have been removed.",
			group, who, how))
		return
	}

	res := membership.RemoveFromGroup(ctx, groupID, user.ID, membership.Options{Delay: membership.DefaultDelay()})
	fields["outcome"] = res.Outcome.String()
	switch res.Outcome {
	case membership.Kicked:
		logger.Info("join gate: unregistered user removed", fields)
		lang := database.NewUserRepository().GetLanguage(user.ID)
		params := map[string]string{"name": user.FirstName}
		if _, err := tb.Send(ctx, user.ID, tolgee.T("telegrambot.welcome.invitetojoin", lang, params)); err != nil {
			// Common: they never opened a private chat with the bot.
			logger.Warn("join gate: could not DM the removed user", map[string]interface{}{
				"user_id": user.ID,
				"error":   err.Error(),
			})
		}
	case membership.AlreadyOut, membership.Gone:
		logger.Info("join gate: unregistered user already out, nothing to do", fields)
	default:
		if res.Err != nil {
			fields["error"] = res.Err.Error()
		}
		logger.Error("join gate: could not remove an unregistered user", fields)
		reason := "unknown error"
		if res.Err != nil {
			reason = res.Err.Error()
		}
		alert.Admins(ctx, fmt.Sprintf("⚠️ <b>Could not remove an unregistered user from %s</b>: %s (%s).\n\n"+
			"Telegram said: %s\nCheck that the bot can ban users there.",
			group, who, how, tolgee.EscapeHTML(reason)))
	}
}
