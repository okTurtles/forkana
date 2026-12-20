// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/globallock"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// Why a reopen was refused.
var (
	ErrNotClosed = errors.New("the case isn't closed")
	// ErrMerged: the case was merged into another, or closed because another case removed the
	// whole article. Either way it can't reopen on its own.
	ErrMerged = errors.New("the case was merged or closed with its article")
	// ErrOpenCaseExists: a newer open case has the case's part and reason, and the reports go
	// there. One open case per part and reason.
	ErrOpenCaseExists = errors.New("another open case has the case's part and reason")
	// ErrArticleRemoved: another case removed the whole article. Only the case that removed it
	// can reopen: a decision here would reverse or edit a removal it didn't make.
	ErrArticleRemoved = errors.New("another case removed the article")
	// ErrBadReason: the reason is missing or longer than MaxAuditSummaryLength. A 422.
	ErrBadReason = util.NewInvalidArgumentErrorf("a reopen needs a reason of at most %d characters", moderation_model.MaxAuditSummaryLength)
)

// checkReopenable checks what the closed case itself allows (ErrMerged, ErrOpenCaseExists,
// ErrArticleRemoved, in that order), whoever reopens it. The case page's CanReopen asks it too.
func checkReopenable(ctx context.Context, c *moderation_model.Case) error {
	if c.MergedIntoIssueID != 0 || c.Resolution == moderation_model.ResolutionMerged || c.Resolution == moderation_model.ResolutionArticleRemoved {
		return ErrMerged
	}
	if c.TargetRepoID == 0 {
		return nil
	}
	open, err := moderation_model.FindOpenCase(ctx, c.TargetRepoID, c.SectionAnchor, c.Reason)
	if err != nil {
		return fmt.Errorf("find an open case on the part: %w", err)
	}
	if open != nil {
		return ErrOpenCaseExists
	}
	if c.Decision == moderation_model.DecisionRemoved && c.RemoveScope == moderation_model.RemoveArticle {
		return nil // the case that removed the article
	}
	repo, err := repo_model.GetRepositoryByID(ctx, c.TargetRepoID)
	if err != nil && !repo_model.IsErrRepoNotExist(err) {
		return fmt.Errorf("get case article: %w", err)
	}
	if err == nil && repo.IsModerationTombstone() {
		return ErrArticleRemoved
	}
	return nil
}

// ReopenCase reopens a closed case so it can be decided again (report review, 1.6; foundations
// decisions 13). Any moderator who can act on the case can (checkCanAct). The case goes back to
// the Queue unassigned, and shows Reopened (Case.IsReexamining) with the reason, which is
// written in the reopened audit entry: moderators read it, nobody else is told. The earlier
// decision, its verdicts and the reason issues stay as they are until the new decision, which
// supersedes them.
//
// Refusals come in this order: ErrNotClosed, ErrMerged, ErrOpenCaseExists, ErrArticleRemoved,
// ErrCannotAct, ErrBadReason. It runs
// under the article's lock then the case's, in one transaction, and notifies nobody.
func ReopenCase(ctx context.Context, doer *user_model.User, caseIssueID int64, reason string) (*issues_model.Issue, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return nil, err
	}
	reason = strings.TrimSpace(reason)
	c, err := moderation_model.GetCase(ctx, caseIssueID)
	if err != nil {
		return nil, fmt.Errorf("get case %d: %w", caseIssueID, err)
	}
	if c == nil {
		return nil, util.NewNotExistErrorf("issue %d isn't a case", caseIssueID)
	}
	// The article's lock, as the decision takes it: a reopen can't race a decision that closes
	// the article's other cases.
	if c.TargetRepoID != 0 {
		release, err := globallock.Lock(ctx, articleLockKey(c.TargetRepoID))
		if err != nil {
			return nil, fmt.Errorf("lock the article's cases: %w", err)
		}
		defer release()
	}

	var issue *issues_model.Issue
	err = inCaseLock(ctx, caseIssueID, func(ctx context.Context) error {
		var c *moderation_model.Case
		var err error
		issue, c, err = getCaseIssue(ctx, caseIssueID) // again, under the locks
		if err != nil {
			return err
		}
		if !issue.IsClosed {
			return ErrNotClosed
		}
		// Under the article's lock, as SubmitReport looks for an open case.
		if err := checkReopenable(ctx, c); err != nil {
			return err
		}
		if err := checkCanAct(ctx, doer, c); err != nil {
			return err
		}
		if reason == "" || utf8.RuneCountInString(reason) > moderation_model.MaxAuditSummaryLength {
			return ErrBadReason
		}

		// The model-level reopen: no notification.
		if _, err := issues_model.ReopenIssue(ctx, issue, doer); err != nil {
			return fmt.Errorf("reopen case: %w", err)
		}
		if err := moderation_model.MarkReopened(ctx, c.IssueID, c.NextReopenedUnix(timeutil.TimeStampNow())); err != nil {
			return fmt.Errorf("mark reopened: %w", err)
		}
		// Back to the Queue: the holder is removed, with its timeline entry. ToggleIssueAssignee
		// reads issue.Assignees to tell a removal from an addition.
		if err := issue.LoadAssignees(ctx); err != nil {
			return fmt.Errorf("load case assignees: %w", err)
		}
		for _, holder := range slices.Clone(issue.Assignees) {
			if _, _, err := issues_model.ToggleIssueAssignee(ctx, issue, doer, holder.ID); err != nil {
				return fmt.Errorf("unassign case: %w", err)
			}
		}
		if err := moderation_model.EndAssignment(ctx, c.IssueID); err != nil {
			return fmt.Errorf("end assignment: %w", err)
		}
		// The one audit summary written by a person (models/moderation's Audit): the reason.
		return insertAssignAudit(ctx, doer.ID, actorRole(doer), moderation_model.AuditReopened, c, reason)
	})
	if err != nil {
		return nil, err
	}
	issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	return issue, nil
}
