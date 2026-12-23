// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"

	moderation_model "code.gitea.io/gitea/models/moderation"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
)

// deadlineBatchSize is how many cases past their deadline the check reads at a time.
const deadlineBatchSize = 100

// CheckDeadlines gives every open Request sources case whose deadline has passed back to its
// moderator as Deadline passed, and raises its priority (the moderation_deadline_check cron).
// Nothing is removed: the moderator decides. A case nobody holds stays in the queue, where the
// priority brings it up. One that came back because the owner did something keeps that status
// and only gets the priority. It returns how many cases it changed.
func CheckDeadlines(ctx context.Context) (int, error) {
	if !setting.Moderation.Enabled {
		return 0, nil
	}
	handled := 0
	var errs []error // one case's failure doesn't keep the later ones from coming back
	for {
		errs = nil // a case that failed is still selected, and read again
		ids, err := moderation_model.FindDeadlinePassedCaseIDs(ctx, timeutil.TimeStampNow(), PriorityDeadlinePassed, deadlineBatchSize)
		if err != nil {
			return handled, err
		}
		progressed := false
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return handled, err
			}
			ok, err := passDeadline(ctx, id)
			if err != nil {
				errs = append(errs, fmt.Errorf("case %d: %w", id, err))
				continue
			}
			if ok {
				handled++
				progressed = true
			}
		}
		// A full batch that changed nothing would be read again: stop rather than loop.
		if len(ids) < deadlineBatchSize || !progressed {
			break
		}
	}
	if handled > 0 {
		log.Info("moderation: sources deadline passed, cases updated: %d", handled)
	}
	return handled, errors.Join(errs...)
}

// passDeadline handles one case past its deadline, checked again under its locks: it can have
// been decided, or have come back, since it was selected.
func passDeadline(ctx context.Context, caseIssueID int64) (bool, error) {
	c, err := moderation_model.GetCase(ctx, caseIssueID)
	if err != nil {
		return false, fmt.Errorf("get case %d: %w", caseIssueID, err)
	}
	if c == nil {
		return false, nil
	}
	changed := false
	err = inArticleAndCaseLocks(ctx, c.TargetRepoID, caseIssueID, func(ctx context.Context) error {
		changed = false
		issue, c, err := getCaseIssue(ctx, caseIssueID)
		if err != nil {
			return err
		}
		now := timeutil.TimeStampNow()
		if c.NeedsAdmin || !deadlinePassed(issue, c, now) {
			return nil
		}
		if !c.KeepsAttentionAtDeadline() {
			returned, err := moderation_model.HasAuditSince(ctx, caseIssueID, moderation_model.AuditReturnedToModerator, moderation_model.AttentionDeadlinePassed, c.DecidedUnix)
			if err != nil {
				return fmt.Errorf("check earlier return: %w", err)
			}
			if !returned {
				if err := moderation_model.ReturnToModerator(ctx, caseIssueID, moderation_model.AttentionDeadlinePassed, now); err != nil {
					return fmt.Errorf("return to moderator: %w", err)
				}
				if err := insertAssignAudit(ctx, 0, moderation_model.ActorAutomatic, moderation_model.AuditReturnedToModerator, c, moderation_model.AttentionDeadlinePassed); err != nil {
					return err
				}
				changed = true
			}
		}
		before := issue.Priority
		if err := updateCasePriority(ctx, issue, c); err != nil {
			return err
		}
		changed = changed || issue.Priority != before
		return nil
	})
	if err != nil {
		return false, err
	}
	if changed {
		issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	}
	return changed, nil
}
