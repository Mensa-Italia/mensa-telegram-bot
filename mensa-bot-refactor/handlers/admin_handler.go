package handlers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Mensa-Italia/mensa-telegram-bot/admin"
	"github.com/Mensa-Italia/mensa-telegram-bot/cleanup"
	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
	"github.com/Mensa-Italia/mensa-telegram-bot/membership"
	tb "github.com/Mensa-Italia/mensa-telegram-bot/telegram_bot"
	"github.com/Mensa-Italia/mensa-telegram-bot/tolgee"
)

// Admin-only operational commands. Like /manual_add they are not published in the command
// menu, and they answer nothing at all to a non-admin: their existence must not leak.
//
// Replies are in English and do not go through Tolgee: they are for operators.

// maxListed caps how many members a reply lists, to stay under Telegram's 4096-char limit.
const maxListed = 40

// telegramMaxText is Telegram's limit on one message.
const telegramMaxText = 4096

// adminFromUpdate returns the sender if they are a bot admin in a private chat. Anyone else
// gets ok=false and must be ignored silently.
func adminFromUpdate(update *models.Update, command string) (chatID int64, ok bool) {
	if !IsPrivateChat(update) || update.Message == nil || update.Message.From == nil {
		return 0, false
	}
	userID := update.Message.From.ID
	isAdmin, err := database.NewUserRepository().IsBotAdmin(userID)
	if err != nil {
		logger.Error("Failed to check bot admin status", map[string]interface{}{
			"error": err.Error(), "user_id": userID, "command": command,
		})
		return 0, false
	}
	if !isAdmin {
		logger.Debug("Ignoring admin command from non-admin", map[string]interface{}{"user_id": userID, "command": command})
		return 0, false
	}
	return update.Message.Chat.ID, true
}

// SweepPreviewCommandHandler handles /sweep_preview: a full dry-run sweep on demand, with
// the result sent back to the admin. Nothing is changed, whatever CLEANUP_DRY_RUN says.
func SweepPreviewCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "sweep_preview")
	if !ok {
		return
	}
	logger.Info("Admin requested a sweep preview", map[string]interface{}{"admin_id": update.Message.From.ID})

	tb.Send(ctx, chatID, "🔍 Running a dry-run sweep. It checks every member against the Mensa API, so it can take a minute. Nothing will be changed.")

	report, err := cleanup.Preview(ctx)
	if errors.Is(err, cleanup.ErrSweepInProgress) {
		tb.Send(ctx, chatID, "⏳ A sweep is already running. Try again in a few minutes.")
		return
	}
	if err != nil && !errors.Is(err, cleanup.ErrCircuitBreaker) {
		tb.Send(ctx, chatID, fmt.Sprintf("🚨 <b>Preview failed</b>\n\n<code>%s</code>", tolgee.EscapeHTML(err.Error())))
		return
	}

	groups := map[int64]int{}
	assocRepo := database.NewGroupAssociationRepository()
	for _, u := range report.ExpiredMembers {
		if assocs, err := assocRepo.GetUserGroups(u.TelegramID); err == nil {
			groups[u.TelegramID] = len(assocs)
		} else {
			groups[u.TelegramID] = -1
		}
	}

	tb.Send(ctx, chatID, FormatSweepPreview(report, cleanup.Armed(), groups))
}

// FormatSweepPreview renders a preview report (HTML). groups maps a member's Telegram ID to
// how many groups they are recorded in (-1: unknown).
func FormatSweepPreview(r cleanup.Report, armed bool, groups map[int64]int) string {
	var b strings.Builder
	b.WriteString("🔍 <b>Sweep preview</b> (dry run, nothing was changed)\n\n")
	fmt.Fprintf(&b, "Members: <b>%d</b> · checked %d · skipped %d · inconclusive %d\n", r.TotalMembers, r.Checked, r.Skipped, r.Inconclusive)
	if r.NotFound > 0 {
		fmt.Fprintf(&b, "Expired: <b>%d</b> (of which %d unknown to the Mensa API, 404)\n\n", r.Expired, r.NotFound)
	} else {
		fmt.Fprintf(&b, "Expired: <b>%d</b>\n\n", r.Expired)
	}

	if armed {
		b.WriteString("The scheduled sweep is <b>ARMED</b>: it removes members for real.\n")
	} else {
		b.WriteString("The scheduled sweep is in <b>DRY RUN</b>: it only logs.\n")
	}

	switch {
	case r.BreakerTripped:
		fmt.Fprintf(&b, "🚨 <b>The circuit breaker would trip</b> (%s): a live sweep would remove <b>nobody</b>.\n", tolgee.EscapeHTML(r.BreakerReason))
	case r.Expired == 0:
		b.WriteString("✅ Nobody is expired.\n")
	default:
		b.WriteString("✅ Within the safety limits: a live sweep would remove the members below.\n")
	}
	if r.Checked > 0 && r.Inconclusive*2 >= r.Checked {
		fmt.Fprintf(&b, "⚠️ <b>Mensa API looks unhealthy</b>: %d of %d checks were inconclusive and counted as active.\n", r.Inconclusive, r.Checked)
	}

	if len(r.ExpiredMembers) > 0 {
		b.WriteString("\n<b>Expired members</b>\n")
		notFound := make(map[int64]bool, len(r.NotFoundIDs))
		for _, id := range r.NotFoundIDs {
			notFound[id] = true
		}
		for i, u := range r.ExpiredMembers {
			if i == maxListed {
				fmt.Fprintf(&b, "… and %d more (full list in the logs)\n", len(r.ExpiredMembers)-maxListed)
				break
			}
			n := groups[u.TelegramID]
			groupText := fmt.Sprintf("%d group(s)", n)
			if n < 0 {
				groupText = "groups unknown"
			}
			if notFound[u.TelegramID] {
				groupText += " · 404"
			}
			fmt.Fprintf(&b, "• %s %s · #%d · <code>%d</code> · %s\n",
				tolgee.EscapeHTML(u.FirstName), tolgee.EscapeHTML(u.LastName), u.MemberNumber, u.TelegramID, groupText)
		}
	}

	return truncate(strings.TrimRight(b.String(), "\n"))
}

// PendingCommandHandler handles /pending: every group removal /elimina could not finish.
func PendingCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "pending")
	if !ok {
		return
	}
	rows, err := database.NewPendingRemovalRepository().List(0)
	if err != nil {
		logger.Error("Failed to list pending removals", map[string]interface{}{"error": err.Error()})
		tb.Send(ctx, chatID, fmt.Sprintf("🚨 Could not list pending removals: <code>%s</code>", tolgee.EscapeHTML(err.Error())))
		return
	}
	tb.Send(ctx, chatID, FormatPending(rows))
}

// FormatPending renders the pending-removal queue (HTML).
func FormatPending(rows []database.PendingRemoval) string {
	if len(rows) == 0 {
		return "✅ No pending removals: every /elimina finished."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "⏳ <b>%d pending removal(s)</b>\n", len(rows))
	fmt.Fprintf(&b, "Retried every %s, up to %d attempts.\n", membership.PendingInterval(), membership.MaxPendingAttempts)
	for i, r := range rows {
		if i == maxListed {
			fmt.Fprintf(&b, "\n… and %d more", len(rows)-maxListed)
			break
		}
		status := fmt.Sprintf("%d/%d attempts", r.Attempts, membership.MaxPendingAttempts)
		if r.Attempts >= membership.MaxPendingAttempts {
			status = "🚨 <b>gave up</b>, remove by hand"
		}
		fmt.Fprintf(&b, "\n• user <code>%d</code> in group <code>%d</code>: %s", r.UserID, r.GroupID, status)
		if r.LastError != "" {
			fmt.Fprintf(&b, "\n  <i>%s</i>", tolgee.EscapeHTML(r.LastError))
		}
	}
	return truncate(b.String())
}

// truncate keeps a message under Telegram's limit without cutting through an HTML tag: it
// cuts at the last line break that fits.
func truncate(s string) string {
	if len(s) <= telegramMaxText {
		return s
	}
	const note = "\n… (truncated)"
	cut := strings.LastIndex(s[:telegramMaxText-len(note)], "\n")
	if cut < 0 {
		cut = telegramMaxText - len(note)
	}
	return s[:cut] + note
}

// GroupsCommandHandler handles /groups: every group the bot knows, its standing in each, and
// how many registered members are recorded there.
func GroupsCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "groups")
	if !ok {
		return
	}
	repo := database.NewGroupRepository()
	groups, err := repo.GetAll()
	if err == nil {
		var counts map[int64]int
		if counts, err = repo.MemberCounts(); err == nil {
			tb.Send(ctx, chatID, FormatGroups(groups, counts, probeBotRights(ctx, groups)))
			return
		}
	}
	logger.Error("Failed to list groups", map[string]interface{}{"error": err.Error()})
	tb.Send(ctx, chatID, fmt.Sprintf("🚨 Could not list groups: <code>%s</code>", tolgee.EscapeHTML(err.Error())))
}

// botRights is the bot's live standing in one group, as Telegram reports it.
type botRights struct {
	Invite, Restrict bool
	Err              error // the probe failed: the rights are unknown, not absent
}

// probeBotRights asks Telegram (one getChatMember per group, admin groups only) which rights
// the bot really holds, because the stored status says "admin" but not WHICH rights, and a
// missing can_invite_users silently stops join requests reaching the bot.
func probeBotRights(ctx context.Context, groups []database.Group) map[int64]botRights {
	out := map[int64]botRights{}
	for _, g := range groups {
		if g.Status != database.GroupStatusAdmin {
			continue
		}
		m, err := tb.GetBotChatMember(ctx, g.GroupID)
		if err != nil {
			out[g.GroupID] = botRights{Err: err}
			continue
		}
		inv, res := botRightsOf(m)
		out[g.GroupID] = botRights{Invite: inv, Restrict: res}
	}
	return out
}

// FormatGroups renders the group list (HTML). Admin groups first, then member, unknown and
// left, so the ones needing attention are easy to spot. rights may be nil.
func FormatGroups(groups []database.Group, counts map[int64]int, rights map[int64]botRights) string {
	if len(groups) == 0 {
		return "No groups yet: add the bot to a group and make it an admin."
	}

	rank := map[string]int{database.GroupStatusAdmin: 0, database.GroupStatusMember: 1, "": 2, database.GroupStatusLeft: 3}
	sorted := append([]database.Group(nil), groups...)
	sort.SliceStable(sorted, func(i, j int) bool { return rank[sorted[i].Status] < rank[sorted[j].Status] })

	tally := map[string]int{}
	for _, g := range groups {
		tally[g.Status]++
	}

	var b strings.Builder
	fmt.Fprintf(&b, "👥 <b>%d group(s)</b>: %d admin · %d not admin · %d unknown · %d left\n",
		len(groups), tally[database.GroupStatusAdmin], tally[database.GroupStatusMember], tally[""], tally[database.GroupStatusLeft])
	if tally[database.GroupStatusMember] > 0 {
		b.WriteString("⚠️ Where the bot is not admin it cannot approve join requests or remove anyone.\n")
	}

	for i, g := range sorted {
		if i == maxListed {
			fmt.Fprintf(&b, "\n… and %d more", len(sorted)-maxListed)
			break
		}
		icon, status := "✅", "admin"
		switch g.Status {
		case database.GroupStatusMember:
			icon, status = "⚠️", "not admin"
		case database.GroupStatusLeft:
			icon, status = "🚪", "left"
		case "":
			icon, status = "❔", "status unknown"
		}
		title := g.Title
		if title == "" {
			title = "(no title recorded)"
		}
		line := ""
		if r, ok := rights[g.GroupID]; ok {
			switch {
			case r.Err != nil:
				icon, line = "❔", "\n   rights: could not check"
			case !r.Invite || !r.Restrict:
				icon = "⚠️"
				line = fmt.Sprintf("\n   invite: %s · restrict: %s", yesNo(r.Invite), yesNo(r.Restrict))
				if !r.Invite {
					line += " (join requests NOT delivered)"
				}
			default:
				line = "\n   invite: ✅ · restrict: ✅"
			}
		}
		fmt.Fprintf(&b, "\n%s <b>%s</b> · %s · %d member(s)\n   <code>%d</code>%s", icon, tolgee.EscapeHTML(title), status, counts[g.GroupID], g.GroupID, line)
	}
	return truncate(b.String())
}

func yesNo(v bool) string {
	if v {
		return "✅"
	}
	return "❌"
}

// PanelCommandHandler handles /panel: DMs the admin a one-time sign-in link for the web
// admin panel. The link preview is disabled, so Telegram does not fetch the URL itself.
func PanelCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "panel")
	if !ok {
		return
	}
	adminID := update.Message.From.ID

	if admin.PanelURL() == "" {
		tb.Send(ctx, chatID, "⚠️ The admin panel URL is not configured: set ADMIN_PANEL_URL (or CALLME_BASE_URL).")
		return
	}
	token, err := admin.IssueLoginToken(adminID)
	if err != nil {
		logger.Error("Failed to issue an admin panel login token", map[string]interface{}{"error": err.Error(), "admin_id": adminID})
		tb.Send(ctx, chatID, "🚨 Could not create a sign-in link. Check the logs.")
		return
	}
	logger.Info("Admin panel sign-in link issued", map[string]interface{}{"admin_id": adminID})

	text := fmt.Sprintf("🔐 <a href=\"%s\">Open the admin panel</a>\n\nThe link works once and expires in %d minutes. Do not forward it.",
		tolgee.EscapeHTML(admin.LoginLink(token)), int(admin.LoginTTL.Minutes()))
	disabled := true
	if _, err := b.SendMessage(ctx, &bot.SendMessageParams{
		ChatID:             chatID,
		Text:               text,
		ParseMode:          models.ParseModeHTML,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: &disabled},
	}); err != nil {
		logger.Error("Failed to send the admin panel link", map[string]interface{}{"error": err.Error(), "admin_id": adminID})
	}
}
