package cleanup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/Mensa-Italia/mensa-telegram-bot/database"
	"github.com/Mensa-Italia/mensa-telegram-bot/logger"
	"github.com/Mensa-Italia/mensa-telegram-bot/mtproto"
)

// The deleted-account sweep removes members whose Telegram account no longer exists.
//
// Their row keeps their e-mail claimed, so the person could never register again from a new
// account. Only a positive "deleted" flag from Telegram counts: an account that was merely
// lost (new phone number, lost device) still exists, and an admin removes it from the panel.
//
// The flag is read from the groups' member lists over MTProto, so a deleted account that is in
// no group the bot can read is not found.

// enumerate and enumerateConfigured are the mtproto package, swappable in tests.
var (
	enumerate           = mtproto.Enumerate
	enumerateConfigured = mtproto.Configured
)

// DeletedReport summarises one deleted-account sweep.
type DeletedReport struct {
	Found          int // registered members whose Telegram account is deleted
	Removed        int // rows deleted
	Failed         int // could not be deleted; retried on the next sweep
	UnreadGroups   int // groups whose member list could not be read
	BreakerTripped bool
}

// SweepDeletedAccounts finds registered members with a deleted Telegram account and deletes
// their profile, queueing the group removals in pending_removals in the same transaction
// (membership.DrainPendingRemovals does the kicking).
//
// It ignores CLEANUP_DRY_RUN: that switch guards a judgement about membership, while a
// deleted Telegram account is deleted for good. For the same reason international members
// and bot admins are included, and CLEANUP_MAX_DELETIONS does not apply: deleted accounts
// pile up, and a fixed cap would block the backlog on every sweep. CLEANUP_MAX_FRACTION still
// does, because "most members deleted their account" can only be a bug of ours.
func SweepDeletedAccounts(ctx context.Context) (DeletedReport, error) {
	var report DeletedReport
	if !enumerateConfigured() {
		return report, nil
	}

	groups, err := database.NewGroupRepository().GetActive()
	if err != nil {
		return report, fmt.Errorf("cleanup: loading groups: %w", err)
	}
	userRepo := database.NewUserRepository()
	users, err := userRepo.GetAll()
	if err != nil {
		return report, fmt.Errorf("cleanup: loading members: %w", err)
	}
	registered := make(map[int64]bool, len(users))
	for _, u := range users {
		registered[u.TelegramID] = true
	}

	// The deleted members, each with the groups they were seen in.
	seen := map[int64][]int64{}
	var found []int64
	for i, g := range groups {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		members, err := enumerate(ctx, g.GroupID)
		if err != nil {
			fields := map[string]interface{}{"group_id": g.GroupID, "error": err.Error()}
			if errors.Is(err, mtproto.ErrFloodWait) {
				// Retrying sooner only extends the wait. Act on what was already read.
				report.UnreadGroups += len(groups) - i
				logger.Warn("cleanup: Telegram asked to wait, stopping the deleted-account scan", fields)
				break
			}
			report.UnreadGroups++
			logger.Warn("cleanup: could not read a group's members while looking for deleted accounts", fields)
			continue
		}
		for _, m := range members {
			if !m.Deleted || m.IsBot || !registered[m.UserID] {
				continue
			}
			if _, ok := seen[m.UserID]; !ok {
				found = append(found, m.UserID)
			}
			seen[m.UserID] = append(seen[m.UserID], g.GroupID)
		}
	}

	report.Found = len(found)
	if report.Found == 0 {
		return report, nil
	}
	cfg := cleanupLoadConfig()
	cfg.maxDeletions = 0 // fraction rule only, see above
	if tripped, reason := cleanupBreakerTripped(report.Found, len(users), cfg); tripped {
		report.BreakerTripped = true
		logger.Error("cleanup: circuit breaker tripped on deleted accounts, nobody was removed", map[string]interface{}{
			"reason": reason, "telegram_ids": found,
		})
		return report, ErrCircuitBreaker
	}

	assocRepo := database.NewGroupAssociationRepository()
	for _, userID := range found {
		fields := map[string]interface{}{"telegram_id": userID}
		associations, err := assocRepo.GetUserGroups(userID)
		if err != nil {
			report.Failed++
			fields["error"] = err.Error()
			logger.Error("cleanup: could not load the groups of a deleted account, retrying next sweep", fields)
			continue
		}
		groupIDs := seen[userID]
		for _, a := range associations {
			if !slices.Contains(groupIDs, a.GroupID) {
				groupIDs = append(groupIDs, a.GroupID)
			}
		}
		if err := userRepo.DeleteWithPendingRemovals(userID, groupIDs); err != nil {
			report.Failed++
			fields["error"] = err.Error()
			logger.Error("cleanup: could not delete the member with a deleted Telegram account", fields)
			continue
		}
		report.Removed++
		logger.Info("cleanup: DELETED member whose Telegram account no longer exists", fields)
	}
	return report, nil
}

// DeletedAlert words the admin alert for a deleted-account sweep (HTML). Nothing found,
// no alert.
func DeletedAlert(r DeletedReport, err error) (string, bool) {
	switch {
	case errors.Is(err, ErrCircuitBreaker):
		return fmt.Sprintf("🚨 <b>Deleted-account sweep aborted by the circuit breaker</b>\n\n"+
			"%d members appear to have a deleted Telegram account. <b>Nobody was removed.</b> Their IDs are in the logs.", r.Found), true
	case err != nil, r.Found == 0:
		return "", false
	}

	return fmt.Sprintf("🧹 <b>Deleted accounts</b>: removed %d of %d member(s). The group removals follow shortly.", r.Removed, r.Found), true
}
