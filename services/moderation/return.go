// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"

	"code.gitea.io/gitea/models/db"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/globallock"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
)

// staleBatchSize is how many stale cases the 48h return reads at a time.
const staleBatchSize = 100

// ReturnStaleAssignments gives back to the queue every assigned case left untouched for
// [moderation] ASSIGNMENT_TIMEOUT, except while it waits for the owner or a site admin (the
// moderation_return_stale_assignments cron). The assignee is removed without a timeline
// comment, which would need an author; the returned_to_queue audit entry, summary "timeout",
// is the record. It returns how many cases went back.
func ReturnStaleAssignments(ctx context.Context) (int, error) {
	if !setting.Moderation.Enabled {
		return 0, nil
	}
	before := timeutil.TimeStampNow().AddDuration(-setting.Moderation.AssignmentTimeout)
	returned := 0
	for {
		stale, err := moderation_model.FindStaleAssignedCases(ctx, before, staleBatchSize)
		if err != nil {
			return returned, err
		}
		progressed := false
		for _, s := range stale {
			if err := ctx.Err(); err != nil {
				return returned, err
			}
			ok, err := returnStaleAssignment(ctx, s, before)
			if err != nil {
				return returned, err
			}
			if ok {
				returned++
				progressed = true
			}
		}
		// A full batch that returned nothing would be read again: stop rather than loop.
		if len(stale) < staleBatchSize || !progressed {
			break
		}
	}
	if returned > 0 {
		log.Info("moderation: returned %d stale cases to the queue", returned)
	}
	return returned, nil
}

// returnStaleAssignment returns one case under its lock, if it is still stale and still held
// by the same moderator: one who has just acted on it keeps it.
func returnStaleAssignment(ctx context.Context, s moderation_model.StaleAssignment, before timeutil.TimeStamp) (bool, error) {
	release, err := globallock.Lock(ctx, assignLockKey(s.IssueID))
	if err != nil {
		return false, fmt.Errorf("lock the case: %w", err)
	}
	defer release()
	returned := false
	err = db.WithTx(ctx, func(ctx context.Context) error {
		returned = false
		stale, err := moderation_model.IsStaleAssignment(ctx, s, before)
		if err != nil {
			return fmt.Errorf("check stale case %d: %w", s.IssueID, err)
		}
		if !stale {
			return nil
		}
		c, err := moderation_model.GetCase(ctx, s.IssueID)
		if err != nil {
			return fmt.Errorf("get case %d: %w", s.IssueID, err)
		}
		if c == nil { // can't happen: the selection joins moderation_case
			return fmt.Errorf("case %d has no moderation_case row", s.IssueID)
		}
		if _, err := moderation_model.RemoveCaseAssignee(ctx, s.IssueID, s.AssigneeID); err != nil {
			return fmt.Errorf("remove assignee: %w", err)
		}
		if err := moderation_model.EndAssignment(ctx, s.IssueID); err != nil {
			return fmt.Errorf("end assignment: %w", err)
		}
		if err := insertAssignAudit(ctx, 0, moderation_model.ActorAutomatic, moderation_model.AuditReturnedToQueue, c, "timeout"); err != nil {
			return err
		}
		returned = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if returned {
		issue_indexer.UpdateIssueIndexer(ctx, s.IssueID)
	}
	return returned, nil
}
