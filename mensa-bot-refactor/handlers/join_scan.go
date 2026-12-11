package handlers

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
	"github.com/Mensa-Italia/mensa-telegram-bot/model"
	tb "github.com/Mensa-Italia/mensa-telegram-bot/telegram_bot"
	"github.com/Mensa-Italia/mensa-telegram-bot/tolgee"
)

// The periodic join-request scan.
//
// A bot CANNOT list a group's pending Telegram join requests (messages.getChatInviteImporters
// is user-only), so this works on our own pending_join_requests buffer. Before it existed
// nothing ever looked at a buffered row again unless its user happened to register or type
// /approva, and rows sat there for weeks.
//
// Lives in handlers, not its own package, because it reuses the unexported approve logic
// (tryApproveAndAssociate) that the handlers share.

const (
	defaultJoinScanMinutes = 60

	// joinScanFirstDelay lets the bot finish starting (command menu, group refresh) before
	// the first pass starts calling Telegram.
	joinScanFirstDelay = time.Minute

	// A reminder is sent once the request is at least this old (a person who just asked has
	// just been invited by the join handler, so reminding them now would be a duplicate) ...
	joinReminderMinAge = 24 * time.Hour
	// ... and only while it is younger than this. Past it, one more DM will not help.
	joinReminderMaxAge = 7 * 24 * time.Hour
)

// JoinScanReport summarises one pass.
type JoinScanReport struct {
	Scanned      int // rows looked at
	Approved     int // registered user, request approved, row consumed
	StaleDeleted int // Telegram says the request no longer exists: row deleted
	Reminded     int // reminder DM delivered
	RemindFailed int // reminder DM could not be delivered (normal: user never started the bot)
	Failed       int // approve failed for another reason: row kept, retried next pass
}

var joinScanning atomic.Bool

// JoinScanInterval is the pass period from JOIN_SCAN_INTERVAL_MINUTES (default 60). 0 or
// less disables the scan, so enabled is false.
func JoinScanInterval() (interval time.Duration, enabled bool) {
	m := defaultJoinScanMinutes
	if raw := strings.TrimSpace(os.Getenv("JOIN_SCAN_INTERVAL_MINUTES")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			logger.Warn("joinscan: invalid JOIN_SCAN_INTERVAL_MINUTES, using the default", map[string]interface{}{
				"value": raw, "default": defaultJoinScanMinutes,
			})
		} else {
			m = v
		}
	}
	if m <= 0 {
		return 0, false
	}
	return time.Duration(m) * time.Minute, true
}

// StartJoinScan runs the scan on a ticker until ctx is cancelled. It blocks, so call it as
// `go handlers.StartJoinScan(ctx)`. One pass runs shortly after start: the buffer holds
// real people waiting to get in, so there is no reason to wait a full interval.
func StartJoinScan(ctx context.Context) {
	interval, enabled := JoinScanInterval()
	if !enabled {
		logger.Info("joinscan: disabled (JOIN_SCAN_INTERVAL_MINUTES is 0)")
		return
	}
	logger.Info("joinscan: scheduler started", map[string]interface{}{"interval": interval.String()})

	select {
	case <-ctx.Done():
		return
	case <-time.After(joinScanFirstDelay):
	}
	RunJoinScan(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			RunJoinScan(ctx)
		}
	}
}

// isStaleJoinRequestError reports whether a Telegram error means the join request is gone
// for good (an admin handled it, the user left, or they got in another way), so the buffered
// row can never be approved and should be dropped rather than retried.
func isStaleJoinRequestError(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToUpper(err.Error())
	for _, marker := range []string{"HIDE_REQUESTER_MISSING", "USER_ALREADY_PARTICIPANT", "USER_ALREADY_INVITED"} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

// RunJoinScan makes one pass over pending_join_requests. A second concurrent call (the
// ticker racing /joinscan) returns an empty report instead of doubling up on Telegram.
func RunJoinScan(ctx context.Context) JoinScanReport {
	var report JoinScanReport
	if !joinScanning.CompareAndSwap(false, true) {
		return report
	}
	defer joinScanning.Store(false)

	pendingRepo := database.NewPendingJoinRequestRepository()
	userRepo := database.NewUserRepository()

	rows, err := pendingRepo.ListAll()
	if err != nil {
		logger.Error("joinscan: could not read pending join requests", map[string]interface{}{"error": err.Error()})
		return report
	}
	report.Scanned = len(rows)

	// Users with a reminder on record already: they get no second DM for a newer request.
	reminded := map[int64]bool{}
	for _, r := range rows {
		if r.RemindedAt != nil {
			reminded[r.UserID] = true
		}
	}

	// Which rows are due a reminder is decided in SQL (age window, never reminded).
	now := time.Now()
	due := map[[2]int64]bool{}
	dueRows, err := pendingRepo.ListRemindable(now, joinReminderMinAge, joinReminderMaxAge)
	if err != nil {
		// Not fatal: approvals still run; nobody is reminded this pass.
		logger.Warn("joinscan: could not select reminder candidates", map[string]interface{}{"error": err.Error()})
	}
	for _, r := range dueRows {
		due[[2]int64{r.UserID, r.GroupID}] = true
	}

	registered := map[int64]bool{} // memoised per user: one lookup however many groups
	isRegistered := func(userID int64) (bool, error) {
		if v, ok := registered[userID]; ok {
			return v, nil
		}
		v, err := userRepo.Exists(userID)
		if err == nil {
			registered[userID] = v
		}
		return v, err
	}

	for _, row := range rows {
		if ctx.Err() != nil {
			break
		}
		fields := map[string]interface{}{"user_id": row.UserID, "group_id": row.GroupID}

		ok, err := isRegistered(row.UserID)
		if err != nil {
			// Never read a DB error as "not registered": that would send a reminder to a member.
			fields["error"] = err.Error()
			logger.Warn("joinscan: could not check registration, skipping row this pass", fields)
			report.Failed++
			continue
		}

		if ok {
			lang := userRepo.GetLanguage(row.UserID)
			err := tryApproveAndAssociate(ctx, row.UserID, row.GroupID, "", lang, false)
			switch {
			case err == nil:
				report.Approved++ // tryApproveAndAssociate already deleted the row
			case isStaleJoinRequestError(err):
				fields["error"] = err.Error()
				if delErr := pendingRepo.Delete(row.UserID, row.GroupID); delErr != nil {
					fields["delete_error"] = delErr.Error()
					logger.Warn("joinscan: stale request could not be deleted", fields)
					report.Failed++
					continue
				}
				report.StaleDeleted++
				logger.Info("joinscan: request no longer exists on Telegram, dropped the row", fields)
			default:
				fields["error"] = err.Error()
				logger.Warn("joinscan: could not approve, will retry next pass", fields)
				report.Failed++
			}
			continue
		}

		// Still unregistered. Keep the row: the user may yet register, and the buffer is how
		// they get let in. At most remind them, once.
		if !due[[2]int64{row.UserID, row.GroupID}] || reminded[row.UserID] {
			continue
		}
		// Do not interrupt a registration in progress; they are already doing what the DM asks.
		if model.Drafts.Exists(row.UserID) {
			continue
		}

		// Marked before anything else can go wrong, and whatever the outcome: never retry.
		reminded[row.UserID] = true
		if delivered := sendJoinReminder(ctx, row.UserID, userRepo.GetLanguage(row.UserID)); delivered {
			report.Reminded++
		} else {
			report.RemindFailed++
		}
		if err := pendingRepo.MarkReminded(row.UserID, now); err != nil {
			fields["error"] = err.Error()
			logger.Warn("joinscan: could not record the reminder", fields)
		}
	}

	logger.Info("joinscan: pass complete", map[string]interface{}{
		"scanned": report.Scanned, "approved": report.Approved, "stale_deleted": report.StaleDeleted,
		"reminded": report.Reminded, "remind_failed": report.RemindFailed, "failed": report.Failed,
	})
	return report
}

// sendJoinReminder DMs the same invitation the join handler sends. It reports whether the
// DM was delivered; failure is the normal outcome for a user who never opened the bot.
func sendJoinReminder(ctx context.Context, userID int64, lang string) bool {
	// The key interpolates {name}, which the buffer does not store. Ask Telegram for it
	// (works only for users the bot has met), and pass an empty string otherwise so the
	// placeholder is replaced instead of shown raw.
	name := ""
	if chat, err := tb.GetChat(ctx, userID); err == nil && chat != nil {
		name = chat.FirstName
	}
	text := tolgee.T("telegrambot.welcome.invitetojoin", lang, map[string]string{"name": name})
	if _, err := tb.Send(ctx, userID, text); err != nil {
		logger.Debug("joinscan: reminder DM not delivered", map[string]interface{}{"user_id": userID, "error": err.Error()})
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Admin commands
// ---------------------------------------------------------------------------

// JoinRequestsCommandHandler handles /joinrequests: the hanging requests per group.
func JoinRequestsCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "joinrequests")
	if !ok {
		return
	}
	rows, err := database.NewPendingJoinRequestRepository().ListAll()
	if err != nil {
		logger.Error("Failed to list pending join requests", map[string]interface{}{"error": err.Error()})
		tb.Send(ctx, chatID, fmt.Sprintf("🚨 Could not list join requests: <code>%s</code>", tolgee.EscapeHTML(err.Error())))
		return
	}

	userRepo := database.NewUserRepository()
	registered := map[int64]bool{}
	for _, r := range rows {
		if _, seen := registered[r.UserID]; seen {
			continue
		}
		v, err := userRepo.Exists(r.UserID)
		if err != nil {
			logger.Error("Failed to check registration for /joinrequests", map[string]interface{}{"error": err.Error(), "user_id": r.UserID})
			tb.Send(ctx, chatID, fmt.Sprintf("🚨 Could not check registrations: <code>%s</code>", tolgee.EscapeHTML(err.Error())))
			return
		}
		registered[r.UserID] = v
	}

	titles := map[int64]string{}
	if groups, err := database.NewGroupRepository().GetAll(); err == nil {
		for _, g := range groups {
			titles[g.GroupID] = g.Title
		}
	}
	tb.Send(ctx, chatID, FormatJoinRequests(rows, registered, titles, time.Now()))
}

// JoinScanCommandHandler handles /joinscan: run one pass now and report it.
func JoinScanCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "joinscan")
	if !ok {
		return
	}
	logger.Info("Admin requested a join request scan", map[string]interface{}{"admin_id": update.Message.From.ID})
	if joinScanning.Load() {
		tb.Send(ctx, chatID, "⏳ A scan is already running. Try again in a moment.")
		return
	}
	r := RunJoinScan(ctx)
	tb.Send(ctx, chatID, fmt.Sprintf(
		"🔎 <b>Join request scan</b>\nScanned: %d\nApproved: %d\nStale, deleted: %d\nReminded: %d (DM not delivered: %d)\nFailed, will retry: %d",
		r.Scanned, r.Approved, r.StaleDeleted, r.Reminded, r.RemindFailed, r.Failed))
}

// FormatJoinRequests renders the buffer grouped by group (HTML), largest backlog first.
// registered maps user id to "has a profile now"; titles maps group id to its title.
func FormatJoinRequests(rows []database.PendingJoinRequest, registered map[int64]bool, titles map[int64]string, now time.Time) string {
	if len(rows) == 0 {
		return "✅ No hanging join requests."
	}

	type agg struct {
		groupID    int64
		count      int
		registered int
		oldest     time.Time
	}
	byGroup := map[int64]*agg{}
	for _, r := range rows {
		a := byGroup[r.GroupID]
		if a == nil {
			a = &agg{groupID: r.GroupID, oldest: r.CreatedAt}
			byGroup[r.GroupID] = a
		}
		a.count++
		if registered[r.UserID] {
			a.registered++
		}
		if r.CreatedAt.Before(a.oldest) {
			a.oldest = r.CreatedAt
		}
	}
	list := make([]*agg, 0, len(byGroup))
	for _, a := range byGroup {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].groupID < list[j].groupID
	})

	var b strings.Builder
	fmt.Fprintf(&b, "📨 <b>%d hanging join request(s)</b> in %d group(s)\n", len(rows), len(list))
	b.WriteString("Registered ones are approved by the next scan (/joinscan runs it now).\n")
	for i, a := range list {
		if i == maxListed {
			fmt.Fprintf(&b, "\n… and %d more group(s)", len(list)-maxListed)
			break
		}
		title := titles[a.groupID]
		if title == "" {
			title = "(no title recorded)"
		}
		fmt.Fprintf(&b, "\n<b>%s</b> <code>%d</code>\n   %d request(s) · oldest %s · %d registered · %d not\n",
			tolgee.EscapeHTML(title), a.groupID, a.count, formatAge(now.Sub(a.oldest)), a.registered, a.count-a.registered)
	}
	return truncate(strings.TrimRight(b.String(), "\n"))
}

// formatAge renders a duration as days or hours, whichever reads better for a backlog.
func formatAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= 48*time.Hour {
		return fmt.Sprintf("%dd", int(d.Hours())/24)
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}
