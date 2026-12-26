// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	user_model "code.gitea.io/gitea/models/user"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// Why an action on a case's requested sources was refused. The handler answers each with a 409.
var (
	// ErrSourcesNotRequested: no sources are requested on the case, or (Keep waiting) it is
	// escalated.
	ErrSourcesNotRequested = errors.New("no sources are requested on this case")
	// ErrDeadlinePassed: the owner's time is over, so the case can't go on waiting for them.
	ErrDeadlinePassed = errors.New("the deadline for the sources has passed")
)

// CaseSources is the case page's follow-up of a Request sources: what was flagged, and what the
// doer can do about it.
type CaseSources struct {
	Passages []CaseSourcePassage // in article order
	// CanMarkSourced: the doer can mark a passage as sourced, or take the mark back.
	CanMarkSourced bool
	// CanKeepWaiting: the case came back before the deadline, and the doer can put it back to
	// waiting for the owner.
	CanKeepWaiting bool
}

// CaseSourcePassage is a flagged passage. The quote is plain text.
type CaseSourcePassage struct {
	SubmissionID int64  // what MarkSourced takes; 0 for the case's part
	SectionTitle string // as DecisionPassage's
	Quote        string // "" when the case's part itself is flagged
	Sourced      bool
}

// caseSources builds the follow-up, or returns nil when no sources are requested on the case.
func caseSources(issue *issues_model.Issue, c *moderation_model.Case, audit []*moderation_model.Audit, canDecide bool, parts []ArticlePart) (*CaseSources, error) {
	if issue.IsClosed || !sourcesRequested(c, audit) {
		return nil, nil
	}
	blocks, err := moderation_model.ParseFlaggedBlocks(c.FlaggedBlocks)
	if err != nil {
		return nil, fmt.Errorf("decode flagged blocks: %w", err)
	}
	titles := partTitles(parts)
	s := &CaseSources{
		Passages:       make([]CaseSourcePassage, 0, len(blocks)),
		CanMarkSourced: canDecide,
		CanKeepWaiting: canDecide && c.WaitingOn != moderation_model.WaitingOnOwner && checkKeepWaiting(issue, c) == nil,
	}
	for _, b := range blocks {
		s.Passages = append(s.Passages, CaseSourcePassage{SubmissionID: b.SubmissionID, SectionTitle: titles[b.SectionAnchor], Quote: b.Quote, Sourced: b.Sourced})
	}
	return s, nil
}

// MarkSourced records whether a flagged passage has its source now: the moderator decides, it
// is never detected. passage is its submission id, 0 for a case that flags its part; other
// reports of the same passage are marked with it, as the owner sees one claim. The doer
// holds the case (checkCanDecide). It leaves the case's attention and assignment timer alone:
// checking one claim of several isn't acting on the case yet. Marking what is already marked
// changes nothing.
func MarkSourced(ctx context.Context, doer *user_model.User, caseIssueID, passage int64, sourced bool) error {
	_, err := onRequestedSources(ctx, doer, caseIssueID, func(ctx context.Context, _ *issues_model.Issue, c *moderation_model.Case) (bool, error) {
		requested, err := loadSourcesRequested(ctx, c)
		if err != nil {
			return false, err
		}
		if !requested {
			return false, ErrSourcesNotRequested
		}
		blocks, err := moderation_model.ParseFlaggedBlocks(c.FlaggedBlocks)
		if err != nil {
			return false, fmt.Errorf("decode flagged blocks: %w", err)
		}
		at := slices.IndexFunc(blocks, func(b moderation_model.FlaggedBlock) bool { return b.SubmissionID == passage })
		if at < 0 {
			return false, ErrBadPassages
		}
		claim, changed := claimKeyOf(blocks[at], ""), false
		for i := range blocks {
			if claimKeyOf(blocks[i], "") == claim {
				changed = changed || blocks[i].Sourced != sourced
				blocks[i].Sourced = sourced
			}
		}
		if !changed {
			return false, nil
		}
		encoded, err := moderation_model.MarshalFlaggedBlocks(blocks)
		if err != nil {
			return false, fmt.Errorf("encode flagged blocks: %w", err)
		}
		if err := moderation_model.SetFlaggedBlocks(ctx, c.IssueID, encoded); err != nil {
			return false, fmt.Errorf("set flagged blocks: %w", err)
		}
		summary := util.Iif(sourced, "sourced:", "unsourced:") + strconv.FormatInt(passage, 10)
		return true, insertAssignAudit(ctx, doer.ID, actorRole(doer), moderation_model.AuditClaimSourced, c, summary)
	})
	return err
}

// KeepWaiting puts a case whose sources were requested back to waiting for its owner, until the
// same deadline: what the owner changed isn't enough yet. The 48-hour return skips it again,
// and the owner's next change brings it back. The doer holds the case (checkCanDecide). On a
// case that already waits for the owner it changes nothing.
func KeepWaiting(ctx context.Context, doer *user_model.User, caseIssueID int64) error {
	changed, err := onRequestedSources(ctx, doer, caseIssueID, func(ctx context.Context, issue *issues_model.Issue, c *moderation_model.Case) (bool, error) {
		if err := checkKeepWaiting(issue, c); err != nil {
			return false, err
		}
		if c.WaitingOn == moderation_model.WaitingOnOwner {
			return false, nil
		}
		// StartWaiting clears the case's attention too.
		if err := moderation_model.StartWaiting(ctx, c.IssueID, moderation_model.WaitingOnOwner); err != nil {
			return false, fmt.Errorf("start waiting: %w", err)
		}
		return true, insertAssignAudit(ctx, doer.ID, actorRole(doer), moderation_model.AuditKeptWaiting, c, "")
	})
	if err != nil {
		return err
	}
	if changed {
		issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	}
	return nil
}

// checkKeepWaiting refuses Keep waiting on a case that isn't at Request sources, an escalated
// one included, or whose deadline has passed.
func checkKeepWaiting(issue *issues_model.Issue, c *moderation_model.Case) error {
	if c.Decision != moderation_model.DecisionSourcesRequested || c.NeedsAdmin {
		return ErrSourcesNotRequested
	}
	if deadlinePassed(issue, c, timeutil.TimeStampNow()) {
		return ErrDeadlinePassed
	}
	return nil
}

// onRequestedSources runs fn on a case the doer can decide, in a transaction under the locks a
// decision takes. fn returns whether it changed the case.
func onRequestedSources(ctx context.Context, doer *user_model.User, caseIssueID int64, fn func(context.Context, *issues_model.Issue, *moderation_model.Case) (bool, error)) (bool, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return false, err
	}
	_, c, err := getCaseIssue(ctx, caseIssueID)
	if err != nil {
		return false, err
	}
	changed := false
	err = inArticleAndCaseLocks(ctx, c.TargetRepoID, caseIssueID, func(ctx context.Context) error {
		issue, c, err := getCaseIssue(ctx, caseIssueID) // again, under the locks
		if err != nil {
			return err
		}
		if err := checkCanDecide(ctx, doer, issue, c); err != nil {
			return err
		}
		changed, err = fn(ctx, issue, c)
		return err
	})
	return changed && err == nil, err
}
