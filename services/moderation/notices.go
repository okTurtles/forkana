// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"slices"

	activities_model "code.gitea.io/gitea/models/activities"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/organization"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/modules/util"
)

// What a reporter is told about one reason they reported (Outcome.Kind).
const (
	OutcomeInReview         = "in_review"
	OutcomeNoAction         = "no_action"
	OutcomeSourcesRequested = "sources_requested"
	OutcomeUpheld           = "upheld"          // Outcome.Action says what was done
	OutcomeArticleRemoved   = "article_removed" // another case removed the whole article
)

// What was done about an upheld reason (Outcome.Action).
const (
	ActionFixed          = "fixed" // the owner fixed it
	ActionSectionRemoved = "section_removed"
	ActionArticleRemoved = "article_removed"
)

// Outcome is what a reporter is told about one reason. Two equal outcomes tell them the same
// thing: they are notified only when it changes.
type Outcome struct {
	Kind   string
	Action string // for OutcomeUpheld; "" when the decision behind the verdict isn't known
}

// reportOutcome returns a report's outcome. c is its case, and d the case's latest decision that
// isn't an escalation, or nil. The verdict alone can't tell that sources were requested, and the decision
// alone can't tell a report filed after a reopen, which is still in review.
func reportOutcome(r *moderation_model.Report, c *moderation_model.Case, d *issues_model.ModerationDecisionMeta) Outcome {
	switch {
	case r.OnHold:
		return Outcome{Kind: OutcomeInReview}
	case r.Verdict == moderation_model.VerdictClosed:
		return Outcome{Kind: OutcomeArticleRemoved}
	case d != nil && d.Decision == moderation_model.DecisionSourcesRequested:
		// a report decided before a reopen keeps its verdict when the article's removal closes
		// the case, but the request is over
		if c.Resolution == moderation_model.ResolutionArticleRemoved {
			return Outcome{Kind: OutcomeArticleRemoved}
		}
		return Outcome{Kind: OutcomeSourcesRequested}
	case r.Verdict == moderation_model.VerdictDismissed:
		return Outcome{Kind: OutcomeNoAction}
	case r.Verdict == moderation_model.VerdictUpheld:
		o := Outcome{Kind: OutcomeUpheld}
		switch {
		case d == nil:
		case d.Decision == moderation_model.DecisionResolved:
			o.Action = ActionFixed
		case d.Decision == moderation_model.DecisionRemoved && d.Scope == moderation_model.RemoveArticle:
			o.Action = ActionArticleRemoved
		case d.Decision == moderation_model.DecisionRemoved:
			o.Action = ActionSectionRemoved
		}
		return o
	default:
		return Outcome{Kind: OutcomeInReview}
	}
}

// caseOutcomes returns the outcome of each of a case's reports, and the reports.
func caseOutcomes(ctx context.Context, caseIssueID int64) ([]*moderation_model.Report, map[int64]Outcome, error) {
	reports, err := moderation_model.FindReportsByCase(ctx, caseIssueID)
	if err != nil {
		return nil, nil, fmt.Errorf("find case reports: %w", err)
	}
	decisions, err := moderation_model.FindLatestDecisions(ctx, []int64{caseIssueID})
	if err != nil {
		return nil, nil, fmt.Errorf("find the case's decisions: %w", err)
	}
	c, err := moderation_model.GetCase(ctx, caseIssueID)
	if err != nil {
		return nil, nil, fmt.Errorf("get case %d: %w", caseIssueID, err)
	} else if c == nil {
		return nil, nil, util.NewNotExistErrorf("case %d no longer exists", caseIssueID)
	}
	d := moderation_model.DecisionOf(decisions[caseIssueID])
	outcomes := make(map[int64]Outcome, len(reports))
	for _, r := range reports {
		outcomes[r.IssueID] = reportOutcome(r, c, d)
	}
	return reports, outcomes, nil
}

// decisionNotices collects who a decision tells something new. The rows are written in the
// decision's transaction: a decision is never applied without them, and the article's lock keeps
// two decisions on one send of the report form apart.
type decisionNotices struct {
	caseIssueIDs []int64
	before       map[int64]Outcome // by reason issue, before the decision's writes
}

// track records the outcomes of a case's reports before the decision changes them.
func (n *decisionNotices) track(ctx context.Context, caseIssueID int64) error {
	_, outcomes, err := caseOutcomes(ctx, caseIssueID)
	if err != nil {
		return err
	}
	if n.before == nil {
		n.before = make(map[int64]Outcome, len(outcomes))
	}
	for id, o := range outcomes {
		n.before[id] = o
	}
	n.caseIssueIDs = append(n.caseIssueIDs, caseIssueID)
	return nil
}

// tellReporters notifies the reporters whose outcome the decision changed: one row per send of
// the form, whatever the number of its reasons and cases.
func (n *decisionNotices) tellReporters(ctx context.Context, repo *repo_model.Repository) error {
	var submissionIDs []int64
	reporters := make(map[int64]int64)
	for _, caseIssueID := range n.caseIssueIDs {
		reports, after, err := caseOutcomes(ctx, caseIssueID)
		if err != nil {
			return err
		}
		for _, r := range reports {
			if _, seen := reporters[r.SubmissionID]; seen || after[r.IssueID] == n.before[r.IssueID] {
				continue
			}
			reporters[r.SubmissionID] = r.ReporterID
			submissionIDs = append(submissionIDs, r.SubmissionID)
		}
	}
	if len(submissionIDs) == 0 {
		return nil
	}
	firsts, err := moderation_model.FirstReportIssueIDs(ctx, submissionIDs)
	if err != nil {
		return fmt.Errorf("find the sends' first reports: %w", err)
	}
	rows := make([]activities_model.ModerationOutcome, len(submissionIDs))
	for i, id := range submissionIDs {
		rows[i] = activities_model.ModerationOutcome{UserID: reporters[id], RepoID: repo.ID, IssueID: firsts[id]}
	}
	if err := activities_model.SaveModerationOutcomes(ctx, rows); err != nil {
		return fmt.Errorf("notify the reporters: %w", err)
	}
	return nil
}

// notify tells the reporters and the owner what the decision changed for them. comment is the
// decision's, nil for an escalation, which tells nobody.
func (d *decisionRun) notify(ctx context.Context) error {
	if d.comment == nil || d.c.TargetRepoID == 0 {
		return nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, d.c.TargetRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil // nothing left to open
	} else if err != nil {
		return fmt.Errorf("get case article: %w", err)
	}
	if err := d.notices.tellReporters(ctx, repo); err != nil {
		return err
	}
	meta := moderation_model.DecisionOf(d.comment)
	if meta.Decision != moderation_model.DecisionSourcesRequested {
		if err := endSourceRequest(ctx, d.c.IssueID); err != nil {
			return err
		}
	}
	owner, warned := d.tellsOwner(meta)
	if !owner && !warned {
		return nil
	}
	userIDs, err := alertedUsers(ctx, repo, d.c, owner, warned)
	if err != nil {
		return err
	}
	if replacesAlerts(meta) {
		if err := activities_model.MarkModerationAlertsRead(ctx, d.c.IssueID, userIDs); err != nil {
			return fmt.Errorf("mark the earlier alerts read: %w", err)
		}
	}
	if err := activities_model.CreateModerationAlerts(ctx, userIDs, repo.ID, d.c.IssueID, d.comment.ID); err != nil {
		return fmt.Errorf("notify the owner: %w", err)
	}
	return nil
}

// replacesAlerts reports whether the decision's alert says all that is left of the case's earlier
// ones. A warning still in force isn't said again, a request for sources takes nothing back, and
// another section's removal is one more.
func replacesAlerts(meta *issues_model.ModerationDecisionMeta) bool {
	return !meta.WarningKept && (meta.ReversedScope != "" || meta.ReversedWarning || meta.Scope == moderation_model.RemoveArticle)
}

// endSourceRequest marks the owner's unread "needs a source" alerts of a case read, if it has
// any: the request is over. Its other alerts stay as they are.
func endSourceRequest(ctx context.Context, caseIssueID int64) error {
	requests, err := moderation_model.FindSourceRequests(ctx, caseIssueID)
	if err != nil {
		return fmt.Errorf("find the source requests: %w", err)
	}
	if len(requests) == 0 {
		return nil
	}
	if err := activities_model.MarkDecisionAlertsRead(ctx, caseIssueID, requests); err != nil {
		return fmt.Errorf("mark the source request read: %w", err)
	}
	return nil
}

// tellsOwner reports whether the decision tells the article's owner something new, and whether it
// tells the person warned something new about the warning. No violation and Resolved alone don't:
// they put nothing on the owner's record.
func (d *decisionRun) tellsOwner(meta *issues_model.ModerationDecisionMeta) (owner, warned bool) {
	warned = meta.ReversedWarning || (meta.OwnerAction == OwnerActionWarn && !meta.WarningKept)
	switch {
	case meta.Decision == moderation_model.DecisionSourcesRequested || meta.ReversedScope != "":
		return true, warned
	case meta.Decision != moderation_model.DecisionRemoved:
		return false, warned
	case meta.Scope == moderation_model.RemoveSection:
		// always a new commit that deletes text: removeSection refuses a part that is gone
		return true, warned
	}
	// Removing an article that the superseded decision already removed isn't news, unless the
	// owner was asked for sources since.
	was := moderation_model.DecisionOf(d.prior)
	repeated := was != nil && was.Decision == moderation_model.DecisionRemoved && was.Scope == meta.Scope
	return !repeated || d.requested, warned
}

// setReversed records in meta what the new decision reverses of the Remove it supersedes.
func setReversed(meta, was *issues_model.ModerationDecisionMeta) {
	if was == nil || was.Decision != moderation_model.DecisionRemoved {
		return
	}
	removes := meta.Decision == moderation_model.DecisionRemoved
	// removing the whole article removes the section too
	if !removes || (was.Scope == moderation_model.RemoveArticle && meta.Scope != moderation_model.RemoveArticle) {
		meta.ReversedScope = was.Scope
	}
	meta.ReversedWarning = was.OwnerAction == OwnerActionWarn && meta.OwnerAction != OwnerActionWarn
}

// alertedUsers returns who a decision's alert goes to. owner: the article's owner now, or the
// owners team of an organization. warned: the person a warning was given to or taken back from,
// who may have transferred the article since.
func alertedUsers(ctx context.Context, repo *repo_model.Repository, c *moderation_model.Case, owner, warned bool) ([]int64, error) {
	var ids []int64
	if owner {
		if err := repo.LoadOwner(ctx); err != nil {
			return nil, fmt.Errorf("load the article's owner: %w", err)
		}
		if repo.Owner.IsOrganization() {
			team, err := organization.OrgFromUser(repo.Owner).GetOwnerTeam(ctx)
			if err != nil {
				return nil, fmt.Errorf("get the owners team: %w", err)
			}
			members, err := organization.GetTeamMembers(ctx, &organization.SearchMembersOptions{TeamID: team.ID})
			if err != nil {
				return nil, fmt.Errorf("get the owners: %w", err)
			}
			for _, m := range members {
				ids = append(ids, m.ID)
			}
		} else {
			ids = append(ids, repo.OwnerID)
		}
	}
	if warned && c.TargetUserID != 0 && !slices.Contains(ids, c.TargetUserID) {
		ids = append(ids, c.TargetUserID)
	}
	return ids, nil
}
