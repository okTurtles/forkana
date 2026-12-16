// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"

	moderation_model "code.gitea.io/gitea/models/moderation"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
)

// staleBatchSize is how many stale cases the return reads at a time.
const staleBatchSize = 100

// ReturnStaleAssignments gives back to the queue every assigned case left untouched for
// [moderation] ASSIGNMENT_TIMEOUT, except while it waits for the owner or a site admin (the
// moderation_return_stale_assignments cron). Its assignees are removed without a timeline
// comment, which would need an author; the returned_to_queue audit entry, summary AuditSummaryTimeout,
// is the record. It returns how many cases went back.
func ReturnStaleAssignments(ctx context.Context) (int, error) {
	if !setting.Moderation.Enabled {
		return 0, nil
	}
	before := timeutil.TimeStampNow().AddDuration(-setting.Moderation.AssignmentTimeout)
	returned := 0
	for {
		stale, err := moderation_model.FindStaleCaseIDs(ctx, before, staleBatchSize)
		if err != nil {
			return returned, err
		}
		progressed := false
		for _, id := range stale {
			if err := ctx.Err(); err != nil {
				return returned, err
			}
			ok, err := returnStaleCase(ctx, id, before)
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

// returnStaleCase returns one case under its lock if it is still stale: a moderator who has
// just acted on it, or taken it again, keeps it. Every assignee is removed, so a case is never
// left with a holder and no timer.
func returnStaleCase(ctx context.Context, caseIssueID int64, before timeutil.TimeStamp) (bool, error) {
	returned := false
	err := inCaseLock(ctx, caseIssueID, func(ctx context.Context) error {
		returned = false
		stale, err := moderation_model.IsStaleCase(ctx, caseIssueID, before)
		if err != nil {
			return fmt.Errorf("check stale case %d: %w", caseIssueID, err)
		}
		if !stale {
			return nil
		}
		c, err := moderation_model.GetCase(ctx, caseIssueID)
		if err != nil {
			return fmt.Errorf("get case %d: %w", caseIssueID, err)
		}
		if c == nil { // can't happen: the selection joins moderation_case
			return fmt.Errorf("case %d has no moderation_case row", caseIssueID)
		}
		if err := moderation_model.RemoveCaseAssignees(ctx, caseIssueID); err != nil {
			return fmt.Errorf("remove assignees: %w", err)
		}
		if err := moderation_model.EndAssignment(ctx, caseIssueID); err != nil {
			return fmt.Errorf("end assignment: %w", err)
		}
		if err := insertAssignAudit(ctx, 0, moderation_model.ActorAutomatic, moderation_model.AuditReturnedToQueue, c, moderation_model.AuditSummaryTimeout); err != nil {
			return err
		}
		returned = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if returned {
		issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	}
	return returned, nil
}
