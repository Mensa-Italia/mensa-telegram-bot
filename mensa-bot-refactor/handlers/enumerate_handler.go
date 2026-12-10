package handlers

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
	"github.com/Mensa-Italia/mensa-telegram-bot/mtproto"
	tb "github.com/Mensa-Italia/mensa-telegram-bot/telegram_bot"
	"github.com/Mensa-Italia/mensa-telegram-bot/tolgee"
)

// /enumerate re-reads group member lists over MTProto, on demand.
//
// Enumeration normally runs once, when the bot is PROMOTED in a group. A group where the bot
// was already admin before MTProto was configured never got that moment, so the members who
// were inside before the bot arrived stay invisible to the sweep, /elimina and /profilo. Before
// this command the only fix was to demote the bot and promote it again by hand, group by group.
//
//	/enumerate             every group where the bot is (or may be) admin
//	/enumerate -100123…    just that group
//
// It only ADDS associations for registered members. It never removes anyone.

var (
	// enumerateRunning stops two /enumerate runs overlapping: each group opens its own
	// MTProto connection and bot login, and doubling that up only invites FLOOD_WAIT.
	enumerateRunning atomic.Bool

	// enumerateGroupDelay spaces the groups out, for the same reason. A var for the tests.
	enumerateGroupDelay = 2 * time.Second
)

// enumerateGroupTimeout bounds one group. 40k members at 200 a page with a 300ms delay is
// about a minute, so this is generous.
const enumerateGroupTimeout = 3 * time.Minute

// enumerateOutcome is one group's line in the /enumerate reply.
type enumerateOutcome struct {
	Group  database.Group
	Result enumerationResult
	Err    error
	// Skipped is set, instead of Err, for a group that was not even tried.
	Skipped string
}

// EnumerateCommandHandler handles /enumerate. Admin-only, silent to everyone else.
func EnumerateCommandHandler(ctx context.Context, b *bot.Bot, update *models.Update) {
	chatID, ok := adminFromUpdate(update, "enumerate")
	if !ok {
		return
	}

	if !mtprotoConfigured() {
		tb.Send(ctx, chatID, "🚨 MTProto is not configured: set <code>TG_API_ID</code> and <code>TG_API_HASH</code> (from https://my.telegram.org) and redeploy.")
		return
	}

	targets, skipped, err := enumerateTargets(update.Message.Text)
	if err != nil {
		tb.Send(ctx, chatID, fmt.Sprintf("⚠️ %s\n\nUsage: <code>/enumerate</code> for every admin group, or <code>/enumerate -100…</code> for one.", tolgee.EscapeHTML(err.Error())))
		return
	}
	if len(targets) == 0 && len(skipped) == 0 {
		tb.Send(ctx, chatID, "No groups to read: the bot is not admin anywhere. See /groups.")
		return
	}

	if !enumerateRunning.CompareAndSwap(false, true) {
		tb.Send(ctx, chatID, "⏳ An enumeration is already running. Try again when it finishes.")
		return
	}
	defer enumerateRunning.Store(false)

	logger.Info("Admin requested a group enumeration", map[string]interface{}{
		"admin_id": update.Message.From.ID,
		"groups":   len(targets),
	})
	if len(targets) > 0 {
		tb.Send(ctx, chatID, fmt.Sprintf("🔍 Reading the member list of %d group(s) over MTProto. It only adds registered members to their groups; nobody is removed.", len(targets)))
	}

	outcomes := skipped
	var floodWait time.Duration
	for i, g := range targets {
		if floodWait > 0 {
			// Telegram told us to wait: every further try would fail the same way and only
			// extend the wait.
			outcomes = append(outcomes, enumerateOutcome{Group: g, Skipped: fmt.Sprintf("not tried: Telegram asked to wait %s", floodWait.Round(time.Minute))})
			continue
		}
		if i > 0 && enumerateGroupDelay > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(enumerateGroupDelay):
			}
		}
		if ctx.Err() != nil {
			outcomes = append(outcomes, enumerateOutcome{Group: g, Err: ctx.Err()})
			continue
		}

		groupCtx, cancel := context.WithTimeout(ctx, enumerateGroupTimeout)
		res, err := groupEnumerate(groupCtx, g.GroupID)
		cancel()
		if err != nil {
			logger.Warn("/enumerate: group not read", map[string]interface{}{
				"group_id": g.GroupID,
				"error":    err.Error(),
			})
		}
		if d, ok := mtproto.FloodWait(err); ok {
			floodWait = max(d, time.Minute)
		}
		outcomes = append(outcomes, enumerateOutcome{Group: g, Result: res, Err: err})
	}

	tb.Send(ctx, chatID, FormatEnumeration(outcomes))
}

// enumerateTargets picks the groups to read from the command text.
//
// Without an argument: every group where the bot is admin, plus those whose status is unknown
// (rows from before the status column; the read itself tells us). Groups where the bot is a
// plain member come back as skipped, so the reply says why they were not read. Left groups
// are ignored.
func enumerateTargets(text string) (targets []database.Group, skipped []enumerateOutcome, err error) {
	args := strings.Fields(text)
	repo := database.NewGroupRepository()

	if len(args) > 1 {
		id, perr := strconv.ParseInt(args[1], 10, 64)
		if perr != nil || id >= 0 {
			return nil, nil, fmt.Errorf("%q is not a group id: group ids are negative, like -1001234567890", args[1])
		}
		g, gerr := repo.GetByID(id)
		if gerr != nil || g == nil {
			// Unknown to the database: try anyway. Telegram is the authority on whether the
			// bot is admin there, and the read records the group if it works.
			return []database.Group{{GroupID: id}}, nil, nil
		}
		return []database.Group{*g}, nil, nil
	}

	groups, err := repo.GetActive()
	if err != nil {
		return nil, nil, fmt.Errorf("could not list groups: %v", err)
	}
	for _, g := range groups {
		if g.Status == database.GroupStatusMember {
			skipped = append(skipped, enumerateOutcome{Group: g, Skipped: "the bot is not admin here"})
			continue
		}
		targets = append(targets, g)
	}
	return targets, skipped, nil
}

// FormatEnumeration renders the /enumerate reply (HTML).
func FormatEnumeration(outcomes []enumerateOutcome) string {
	var read, failed, linked, unregistered int
	for _, o := range outcomes {
		switch {
		case o.Skipped != "":
		case o.Err != nil:
			failed++
		default:
			read++
			linked += o.Result.Associated
			unregistered += o.Result.Unregistered
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "👥 <b>Enumeration</b>: %d group(s) read", read)
	if failed > 0 {
		fmt.Fprintf(&b, " · %d failed", failed)
	}
	if skipped := len(outcomes) - read - failed; skipped > 0 {
		fmt.Fprintf(&b, " · %d skipped", skipped)
	}
	fmt.Fprintf(&b, "\nRegistered members linked: <b>%d</b> · not registered: <b>%d</b>\n", linked, unregistered)

	for i, o := range outcomes {
		if i == maxListed {
			fmt.Fprintf(&b, "\n… and %d more (see the logs)", len(outcomes)-maxListed)
			break
		}
		title := o.Group.Title
		if title == "" {
			title = "(no title recorded)"
		}
		switch {
		case o.Skipped != "":
			fmt.Fprintf(&b, "\n⏭ <b>%s</b> · %s", tolgee.EscapeHTML(title), tolgee.EscapeHTML(o.Skipped))
		case o.Err != nil:
			fmt.Fprintf(&b, "\n❌ <b>%s</b> · %s", tolgee.EscapeHTML(title), tolgee.EscapeHTML(enumerationErrorText(o.Err)))
		default:
			fmt.Fprintf(&b, "\n✅ <b>%s</b> · %d members · %d linked · %d not registered",
				tolgee.EscapeHTML(title), o.Result.Members, o.Result.Associated, o.Result.Unregistered)
		}
		fmt.Fprintf(&b, "\n   <code>%d</code>", o.Group.GroupID)
	}

	if unregistered > 0 {
		b.WriteString("\n\nMembers who are not registered are only counted for now: nobody is asked to verify or removed.")
	}
	return truncate(b.String())
}

// enumerationErrorText says what went wrong, and what a human can do about it.
func enumerationErrorText(err error) string {
	switch {
	case errors.Is(err, mtproto.ErrAdminRequired):
		return "the bot is not admin here: promote it (the promotion reads the group by itself)"
	case errors.Is(err, mtproto.ErrParticipantsHidden):
		return "the member list is hidden: ask the group admins to unhide it, then run /enumerate again"
	case errors.Is(err, mtproto.ErrLegacyBasicGroup):
		return "legacy basic group: it must be upgraded to a supergroup first"
	case errors.Is(err, mtproto.ErrIncomplete):
		return "Telegram returned fewer members than it reported, so nothing was trusted: try again later"
	case errors.Is(err, mtproto.ErrFloodWait):
		d, _ := mtproto.FloodWait(err)
		return fmt.Sprintf("Telegram asked to wait %s before the next try: run /enumerate again after that", max(d, time.Minute).Round(time.Minute))
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	default:
		return err.Error()
	}
}
