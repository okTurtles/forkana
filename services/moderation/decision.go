// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/globallock"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// MaxNoteLength is the most characters a decision's note can have.
const MaxNoteLength = 2000

// Request sources' deadline: DefaultDeadlineDays from today when none is given, and at most
// MaxDeadlineDays away. A deadline is the end of a day, in [time] DEFAULT_UI_LOCATION.
const (
	DefaultDeadlineDays = 14
	MaxDeadlineDays     = 90
)

// InvalidDeadline is a DecisionInput.Deadline that isn't a date: the handler sends it so the
// deadline is refused with ErrBadDeadline in its turn, after the case's own checks.
const InvalidDeadline timeutil.TimeStamp = -1

// Why a decision's fields were refused. Each is an invalid argument: the web handler maps it to
// its code, with a 422.
var (
	ErrBadDecision          = util.NewInvalidArgumentErrorf("the decision can't be applied to this case")
	ErrOwnerNoteRequired    = util.NewInvalidArgumentErrorf("the decision needs a note to the owner")
	ErrReporterNoteRequired = util.NewInvalidArgumentErrorf("a dismissal needs an explanation for the reporters")
	ErrNoteTooLong          = util.NewInvalidArgumentErrorf("a note is longer than %d characters", MaxNoteLength)
	ErrBadPassages          = util.NewInvalidArgumentErrorf("the passages aren't reported passages of this case")
	ErrBadDeadline          = util.NewInvalidArgumentErrorf("the deadline must be after today and at most %d days away", MaxDeadlineDays)
)

// ErrAlreadyRequested refuses Request sources on a case whose sources were already requested.
// It is checked after the fields, and the handler answers it with a 409.
var ErrAlreadyRequested = errors.New("sources were already requested on this case")

// DecisionInput is a moderator's decision on a case (the decision box). The notes are
// plain text.
type DecisionInput struct {
	Decision string // a moderation_model.Decision* value
	// OwnerNote goes to the article's owner: required, except on Escalate, which has none.
	OwnerNote string
	// ReporterNote goes to the case's reporters: required for a dismissal, optional otherwise,
	// and none on Escalate.
	ReporterNote string
	// AdminNote goes with Escalate to the site admin: optional, internal.
	AdminNote string
	// Passages are Request sources' passages: submissions of the case's reports not on hold.
	// At least one is needed when the case has a reported passage (an exact or quote-only
	// report); a case without one flags its part instead.
	Passages []int64
	// Deadline is Request sources' deadline, the end of a day (routers/common's
	// ParseDeadlineDateToEndOfDay); 0 means DefaultDeadlineDays from today.
	Deadline timeutil.TimeStamp
}

// DecisionResult is what ApplyDecision did.
type DecisionResult struct {
	Case   *moderation_model.Case
	Issue  *issues_model.Issue
	Closed bool // the decision closed the case
	// ClosedCases are the other cases the decision closed (a whole-article removal).
	ClosedCases []CaseRef
	// ReportIssueIDs are the reason issues the decision gave a verdict to: the reporters told of
	// the outcome, once they are told.
	ReportIssueIDs []int64
	Mine           int // the doer's open cases after the decision
	RoomLeft       int // cases the doer can still take
}

// decisionsNow are the decisions ApplyDecision applies, in the decision box's order. Remove
// isn't applied yet.
var decisionsNow = []string{
	moderation_model.DecisionDismissed,
	moderation_model.DecisionResolved,
	moderation_model.DecisionSourcesRequested,
	moderation_model.DecisionEscalated,
}

// decisionsFor returns the decisions the doer can send: a site admin can't escalate.
func decisionsFor(doer *user_model.User) []string {
	if doer.IsAdmin {
		return slices.DeleteFunc(slices.Clone(decisionsNow), func(d string) bool { return d == moderation_model.DecisionEscalated })
	}
	return slices.Clone(decisionsNow)
}

// DecisionChoices returns the decisions the doer can apply to the case now: the decision box's
// choices. A site admin can't escalate, and sources can be requested only once.
func DecisionChoices(doer *user_model.User, c *moderation_model.Case) []string {
	choices := decisionsFor(doer)
	if c.Decision == moderation_model.DecisionSourcesRequested {
		choices = slices.DeleteFunc(choices, func(d string) bool { return d == moderation_model.DecisionSourcesRequested })
	}
	return choices
}

// ApplyDecision applies a moderator's decision to a case (report review, 1.6; foundations
// decisions 6, 7, 12 and 13):
//
//   - No violation (dismissed) and Resolved give their verdict, dismissed or upheld, to every
//     report of the case that is pending and not on hold, label and close their reason issues,
//     and close the case. Held reports stay pending.
//   - Request sources leaves the case open and with its moderator, waiting for the owner to
//     source the flagged passages by the deadline, and restarts its assignment timer. The
//     verdicts stay pending, and nothing is removed when the deadline passes. The case's next
//     decision gives the verdicts: Resolved ends it as sources-added.
//   - Escalate leaves the case open and with its moderator, waiting for a site admin
//     (status/needs-admin), and restarts its assignment timer. The verdicts stay pending.
//   - A site admin decides an escalated case without holding it (Admin decided): the decision
//     replaces escalated and clears needs-admin. An admin can't escalate. Request sources by an
//     admin gives the case back to its moderator (attention admin_decided) instead of waiting
//     for the owner.
//
// The doer holds the case, or is a site admin deciding an escalated case, and can act on it
// (checkCanAct). Refusals come in this order: ErrCaseClosed, ErrCannotAct, ErrNotYours, then
// the fields (ErrBadDecision, ErrOwnerNoteRequired, ErrReporterNoteRequired, ErrNoteTooLong,
// ErrBadDeadline, ErrBadPassages), then ErrAlreadyRequested.
// Everything is written in one transaction, under the article's lock then the case's: a refused
// decision writes nothing. Nothing is notified: the cases repository is unwatched, and
// telling the reporters and the owner isn't built yet.
func ApplyDecision(ctx context.Context, doer *user_model.User, caseIssueID int64, in DecisionInput) (*DecisionResult, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return nil, err
	}
	in.OwnerNote = strings.TrimSpace(in.OwnerNote)
	in.ReporterNote = strings.TrimSpace(in.ReporterNote)
	in.AdminNote = strings.TrimSpace(in.AdminNote)

	c, err := moderation_model.GetCase(ctx, caseIssueID)
	if err != nil {
		return nil, fmt.Errorf("get case %d: %w", caseIssueID, err)
	}
	if c == nil {
		return nil, util.NewNotExistErrorf("issue %d isn't a case", caseIssueID)
	}
	// The article's lock, as SubmitReport and Change part take it: no report files into the
	// case, and no Change part merges it, while it is being decided.
	if c.TargetRepoID != 0 {
		release, err := globallock.Lock(ctx, articleLockKey(c.TargetRepoID))
		if err != nil {
			return nil, fmt.Errorf("lock the article's cases: %w", err)
		}
		defer release()
	}

	var result *DecisionResult
	err = inCaseLock(ctx, caseIssueID, func(ctx context.Context) error {
		result = nil
		issue, c, err := getCaseIssue(ctx, caseIssueID) // again, under the locks
		if err != nil {
			return err
		}
		if err := checkCanDecide(ctx, doer, issue, c); err != nil {
			return err
		}
		if err := validateDecision(doer, in); err != nil {
			return err
		}
		d := &decisionRun{doer: doer, issue: issue, c: c, in: in, now: timeutil.TimeStampNow()}
		if err := d.checkCaseFields(ctx); err != nil {
			return err
		}
		if err := issue.LoadRepo(ctx); err != nil {
			return fmt.Errorf("load cases repository: %w", err)
		}
		if d.labels, err = coreLabelsByName(ctx, issue.Repo.OwnerID); err != nil {
			return err
		}
		switch in.Decision {
		case moderation_model.DecisionEscalated:
			result, err = d.escalate(ctx)
		case moderation_model.DecisionSourcesRequested:
			result, err = d.requestSources(ctx)
		default:
			result, err = d.closeCase(ctx)
		}
		return err
	})
	if err != nil {
		return nil, err
	}

	issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	for _, id := range result.ReportIssueIDs {
		issue_indexer.UpdateIssueIndexer(ctx, id)
	}
	// Telling the reporters of result.ReportIssueIDs and the owner goes here, after the
	// commit.
	counts, err := assignResult(ctx, doer, nil)
	if err != nil {
		return nil, err
	}
	result.Mine, result.RoomLeft = counts.Mine, counts.RoomLeft
	return result, nil
}

// checkCanDecide refuses a decision on a closed case, on a case the doer can't act on, and on
// a case the doer doesn't hold, unless they are a site admin deciding an escalated case.
func checkCanDecide(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, c *moderation_model.Case) error {
	if issue.IsClosed {
		return ErrCaseClosed
	}
	if err := checkCanAct(ctx, doer, c); err != nil {
		return err
	}
	if c.NeedsAdmin && doer.IsAdmin {
		return nil
	}
	holds, err := isAssignee(ctx, issue, doer)
	if err != nil {
		return err
	}
	if !holds {
		return ErrNotYours
	}
	return nil
}

// isAssignee reports whether the user holds the case.
func isAssignee(ctx context.Context, issue *issues_model.Issue, u *user_model.User) (bool, error) {
	ids, err := issues_model.GetAssigneeIDsByIssue(ctx, issue.ID)
	if err != nil {
		return false, fmt.Errorf("get case assignees: %w", err)
	}
	return slices.Contains(ids, u.ID), nil
}

// validateDecision checks the decision's fields, after the case's own checks.
func validateDecision(doer *user_model.User, in DecisionInput) error {
	if !slices.Contains(decisionsFor(doer), in.Decision) {
		return ErrBadDecision
	}
	for _, note := range []string{in.OwnerNote, in.ReporterNote, in.AdminNote} {
		if utf8.RuneCountInString(note) > MaxNoteLength {
			return ErrNoteTooLong
		}
	}
	if in.Decision == moderation_model.DecisionEscalated {
		return nil
	}
	if in.OwnerNote == "" {
		return ErrOwnerNoteRequired
	}
	if in.Decision == moderation_model.DecisionDismissed && in.ReporterNote == "" {
		return ErrReporterNoteRequired
	}
	return nil
}

// decisionRun applies one decision inside ApplyDecision's transaction.
type decisionRun struct {
	doer   *user_model.User
	issue  *issues_model.Issue
	c      *moderation_model.Case
	in     DecisionInput
	labels map[string]*issues_model.Label
	now    timeutil.TimeStamp
	// Request sources: the checked deadline and the blocks to flag
	deadline timeutil.TimeStamp
	blocks   []moderation_model.FlaggedBlock
}

// checkCaseFields checks the fields that depend on the case, after validateDecision, then the
// case's state for the decision. It writes nothing.
func (d *decisionRun) checkCaseFields(ctx context.Context) error {
	if d.in.Decision != moderation_model.DecisionSourcesRequested {
		return nil
	}
	deadline, err := checkDeadline(d.in.Deadline, d.now.AsTime())
	if err != nil {
		return err
	}
	blocks, err := flaggedBlocks(ctx, d.c, d.in.Passages)
	if err != nil {
		return err
	}
	if d.c.Decision == moderation_model.DecisionSourcesRequested {
		return ErrAlreadyRequested
	}
	d.deadline, d.blocks = deadline, blocks
	return nil
}

// endOfDay returns the last second of t's day, in t's location.
func endOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, t.Location())
}

// DefaultDeadline returns Request sources' default deadline: the end of the day
// DefaultDeadlineDays after now's, in [time] DEFAULT_UI_LOCATION.
func DefaultDeadline(now time.Time) time.Time {
	return endOfDay(now.In(setting.DefaultUILocation).AddDate(0, 0, DefaultDeadlineDays))
}

// checkDeadline returns Request sources' deadline: DefaultDeadline when none is given. A given
// one must be after today and at most MaxDeadlineDays away.
func checkDeadline(deadline timeutil.TimeStamp, now time.Time) (timeutil.TimeStamp, error) {
	if deadline == 0 {
		return timeutil.TimeStamp(DefaultDeadline(now).Unix()), nil
	}
	today := now.In(setting.DefaultUILocation)
	if int64(deadline) <= endOfDay(today).Unix() || int64(deadline) > endOfDay(today.AddDate(0, 0, MaxDeadlineDays)).Unix() {
		return 0, ErrBadDeadline
	}
	return deadline, nil
}

// isPassage reports whether a submission points at a passage: Request sources can flag it.
func isPassage(s *moderation_model.Submission) bool {
	return s.AnchorStatus == moderation_model.AnchorExact || s.AnchorStatus == moderation_model.AnchorQuoteOnly
}

// decidableSubmissions returns the submissions of the case's reports not on hold, oldest first.
func decidableSubmissions(reports []*moderation_model.Report, subs []*moderation_model.Submission) []*moderation_model.Submission {
	notHeld := make(map[int64]bool, len(reports))
	for _, r := range reports {
		if !r.OnHold {
			notHeld[r.SubmissionID] = true
		}
	}
	out := make([]*moderation_model.Submission, 0, len(subs))
	for _, s := range subs {
		if notHeld[s.ID] {
			out = append(out, s)
		}
	}
	return out
}

// flaggedBlocks returns the blocks Request sources flags, in article order: the chosen
// submissions, each of a report of the case not on hold. A whole-article report flags the
// case's part. A case without a reported passage can choose none: it flags its part.
func flaggedBlocks(ctx context.Context, c *moderation_model.Case, passages []int64) ([]moderation_model.FlaggedBlock, error) {
	reports, subs, err := caseReportsAndSubmissions(ctx, c)
	if err != nil {
		return nil, err
	}
	decidable := decidableSubmissions(reports, subs)
	if len(passages) == 0 {
		if slices.ContainsFunc(decidable, isPassage) {
			return nil, ErrBadPassages
		}
		return []moderation_model.FlaggedBlock{{SectionAnchor: c.SectionAnchor}}, nil
	}
	byID := make(map[int64]*moderation_model.Submission, len(decidable))
	for _, s := range decidable {
		byID[s.ID] = s
	}
	blocks := make([]moderation_model.FlaggedBlock, 0, len(passages))
	seen := make(map[int64]bool, len(passages))
	for _, id := range passages {
		s := byID[id]
		if s == nil {
			return nil, ErrBadPassages
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		b := moderation_model.FlaggedBlock{SubmissionID: s.ID, SourceStart: s.SourceStart, SourceEnd: s.SourceEnd, Quote: s.Quote, SectionAnchor: s.SectionAnchor}
		if s.AnchorStatus == moderation_model.AnchorWhole {
			b.SectionAnchor = c.SectionAnchor
		}
		blocks = append(blocks, b)
	}
	slices.SortFunc(blocks, func(a, b moderation_model.FlaggedBlock) int {
		return cmp.Or(cmp.Compare(a.SourceStart, b.SourceStart), cmp.Compare(a.SubmissionID, b.SubmissionID))
	})
	return blocks, nil
}

// closeCase applies No violation or Resolved: the verdicts, the reason issues, the decision
// comment, the case's fields and labels, the audit entry, then the case closes. It keeps its
// assignee, for its history.
func (d *decisionRun) closeCase(ctx context.Context) (*DecisionResult, error) {
	c, issue := d.c, d.issue
	verdict := moderation_model.VerdictUpheld
	if d.in.Decision == moderation_model.DecisionDismissed {
		verdict = moderation_model.VerdictDismissed
	}
	reportIssueIDs, err := d.giveVerdicts(ctx, verdict)
	if err != nil {
		return nil, err
	}
	if err := d.detachUndecidedReports(ctx); err != nil {
		return nil, err
	}

	comment, err := d.addComment(ctx, d.in.OwnerNote, &issues_model.ModerationDecisionMeta{
		Decision: d.in.Decision, ReporterNote: d.in.ReporterNote,
	})
	if err != nil {
		return nil, err
	}
	// A case whose sources were requested ends as sources-added when the owner fixed it.
	if c.Decision == moderation_model.DecisionSourcesRequested && d.in.Decision == moderation_model.DecisionResolved {
		if err := moderation_model.SetResolution(ctx, c.IssueID, moderation_model.ResolutionSourcesAdded); err != nil {
			return nil, fmt.Errorf("set resolution: %w", err)
		}
		c.Resolution = moderation_model.ResolutionSourcesAdded
	}
	// Admin decided: the admin's decision replaces escalated.
	if c.NeedsAdmin {
		if err := moderation_model.SetNeedsAdmin(ctx, c.IssueID, false); err != nil {
			return nil, fmt.Errorf("clear needs-admin: %w", err)
		}
		c.NeedsAdmin = false
	}
	if err := d.setDecision(ctx, d.in.ReporterNote); err != nil {
		return nil, err
	}
	// A closed case waits for nobody, and its attention is cleared.
	if err := moderation_model.StopWaiting(ctx, c.IssueID); err != nil {
		return nil, fmt.Errorf("stop waiting: %w", err)
	}
	c.WaitingOn, c.Attention = "", ""
	if err := d.audit(ctx, moderation_model.AuditDecided, fmt.Sprintf("%d %s", len(reportIssueIDs), verdict), comment.ID); err != nil {
		return nil, err
	}
	// The model-level close: no notification (foundations decisions 8).
	if _, err := issues_model.CloseIssue(ctx, issue, d.doer); err != nil {
		return nil, fmt.Errorf("close case: %w", err)
	}
	return &DecisionResult{Case: c, Issue: issue, Closed: true, ReportIssueIDs: reportIssueIDs}, nil
}

// escalate sends the case to a site admin. The moderator keeps it; it waits for the admin, so
// the 48h return skips it, and its timer restarts (queue-take decisions).
func (d *decisionRun) escalate(ctx context.Context) (*DecisionResult, error) {
	c := d.c
	comment, err := d.addComment(ctx, "", &issues_model.ModerationDecisionMeta{
		Decision: d.in.Decision, AdminNote: d.in.AdminNote,
	})
	if err != nil {
		return nil, err
	}
	if err := moderation_model.SetNeedsAdmin(ctx, c.IssueID, true); err != nil {
		return nil, fmt.Errorf("set needs-admin: %w", err)
	}
	c.NeedsAdmin = true
	// The reporter note of an earlier decision, if any, stays: Escalate has none.
	if err := d.setDecision(ctx, c.ReporterNote); err != nil {
		return nil, err
	}
	// StartWaiting clears the case's attention too.
	if err := moderation_model.StartWaiting(ctx, c.IssueID, moderation_model.WaitingOnAdmin); err != nil {
		return nil, fmt.Errorf("start waiting: %w", err)
	}
	c.WaitingOn, c.Attention = moderation_model.WaitingOnAdmin, ""
	if err := moderation_model.RestartAssignmentTimer(ctx, c.IssueID, d.now); err != nil {
		return nil, fmt.Errorf("restart assignment timer: %w", err)
	}
	c.AssignedUnix = d.now
	if err := d.audit(ctx, moderation_model.AuditEscalated, "", comment.ID); err != nil {
		return nil, err
	}
	return &DecisionResult{Case: c, Issue: d.issue}, nil
}

// requestSources asks the owner to source the flagged passages by the deadline. The case stays
// open and with its moderator; the verdicts stay pending until the next decision. The deadline
// is the case issue's own, so the queue sorts and counts by it.
func (d *decisionRun) requestSources(ctx context.Context) (*DecisionResult, error) {
	c, issue := d.c, d.issue
	blocks, err := moderation_model.MarshalFlaggedBlocks(d.blocks)
	if err != nil {
		return nil, fmt.Errorf("encode flagged blocks: %w", err)
	}
	if err := moderation_model.SetFlaggedBlocks(ctx, c.IssueID, blocks); err != nil {
		return nil, fmt.Errorf("set flagged blocks: %w", err)
	}
	c.FlaggedBlocks = blocks
	// The model-level update: a timeline entry, no notification.
	if err := issues_model.UpdateIssueDeadline(ctx, issue, d.deadline, d.doer); err != nil {
		return nil, fmt.Errorf("set deadline: %w", err)
	}
	issue.DeadlineUnix = d.deadline

	comment, err := d.addComment(ctx, d.in.OwnerNote, &issues_model.ModerationDecisionMeta{
		Decision:     d.in.Decision,
		ReporterNote: d.in.ReporterNote,
		Deadline:     d.deadline.AsTimeInLocation(setting.DefaultUILocation).Format(time.DateOnly),
		FlaggedCount: len(d.blocks),
	})
	if err != nil {
		return nil, err
	}
	adminDecided := c.NeedsAdmin
	if adminDecided {
		if err := moderation_model.SetNeedsAdmin(ctx, c.IssueID, false); err != nil {
			return nil, fmt.Errorf("clear needs-admin: %w", err)
		}
		c.NeedsAdmin = false
	}
	if err := d.setDecision(ctx, d.in.ReporterNote); err != nil {
		return nil, err
	}
	if err := d.audit(ctx, moderation_model.AuditDecided, moderation_model.DecisionSourcesRequested, comment.ID); err != nil {
		return nil, err
	}
	if adminDecided {
		// Admin decided: the case comes back to its moderator, who sees it first. That restarts
		// its timer too.
		if err := moderation_model.ReturnToModerator(ctx, c.IssueID, moderation_model.AttentionAdminDecided, d.now); err != nil {
			return nil, fmt.Errorf("return to moderator: %w", err)
		}
		c.WaitingOn, c.Attention, c.AssignedUnix = "", moderation_model.AttentionAdminDecided, d.now
		if err := d.audit(ctx, moderation_model.AuditReturnedToModerator, moderation_model.AttentionAdminDecided, 0); err != nil {
			return nil, err
		}
		return &DecisionResult{Case: c, Issue: issue}, nil
	}
	// StartWaiting clears the case's attention too.
	if err := moderation_model.StartWaiting(ctx, c.IssueID, moderation_model.WaitingOnOwner); err != nil {
		return nil, fmt.Errorf("start waiting: %w", err)
	}
	c.WaitingOn, c.Attention = moderation_model.WaitingOnOwner, ""
	if err := moderation_model.RestartAssignmentTimer(ctx, c.IssueID, d.now); err != nil {
		return nil, fmt.Errorf("restart assignment timer: %w", err)
	}
	c.AssignedUnix = d.now
	return &DecisionResult{Case: c, Issue: issue}, nil
}

// giveVerdicts sets the verdict of the case's pending reports not on hold, labels their reason
// issues with their outcome and closes them, and returns their ids.
func (d *decisionRun) giveVerdicts(ctx context.Context, verdict moderation_model.Verdict) ([]int64, error) {
	reports, err := moderation_model.FindDecidableReports(ctx, d.c.IssueID)
	if err != nil {
		return nil, fmt.Errorf("find pending reports: %w", err)
	}
	if len(reports) == 0 {
		return nil, nil
	}
	ids := make([]int64, len(reports))
	for i, r := range reports {
		ids[i] = r.IssueID
	}
	if _, err := moderation_model.SetReportVerdicts(ctx, d.c.IssueID, []moderation_model.Verdict{moderation_model.VerdictPending}, verdict, d.doer.ID, d.now); err != nil {
		return nil, fmt.Errorf("set verdicts: %w", err)
	}
	reportIssues, err := issues_model.GetIssuesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("get reason issues: %w", err)
	}
	for _, reportIssue := range reportIssues {
		if err := syncReportOutcome(ctx, reportIssue, verdict, d.labels, d.doer); err != nil {
			return nil, err
		}
		if reportIssue.IsClosed {
			continue
		}
		if _, err := issues_model.CloseIssue(ctx, reportIssue, d.doer); err != nil {
			return nil, fmt.Errorf("close reason issue %d: %w", reportIssue.ID, err)
		}
	}
	return ids, nil
}

// detachUndecidedReports removes the case's dependency on the reason issues that are still
// open once the verdicts are given: the held reports (Story 2.7), which stay pending. The
// dependency is only the cases repository's close guard (foundations decisions, structure);
// moderation_report.case_issue_id still links them to the case.
func (d *decisionRun) detachUndecidedReports(ctx context.Context) error {
	reports, err := moderation_model.FindReportsByCase(ctx, d.c.IssueID)
	if err != nil {
		return fmt.Errorf("find case reports: %w", err)
	}
	ids := make([]int64, 0, len(reports))
	for _, r := range reports {
		if r.OnHold {
			ids = append(ids, r.IssueID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	reportIssues, err := issues_model.GetIssuesByIDs(ctx, ids)
	if err != nil {
		return fmt.Errorf("get held reason issues: %w", err)
	}
	for _, reportIssue := range reportIssues {
		if reportIssue.IsClosed {
			continue
		}
		err := issues_model.RemoveIssueDependency(ctx, d.doer, d.issue, reportIssue, issues_model.DependencyTypeBlockedBy)
		if err != nil && !issues_model.IsErrDependencyNotExists(err) {
			return fmt.Errorf("detach held report %d: %w", reportIssue.ID, err)
		}
	}
	return nil
}

// addComment adds the decision to the case's timeline. Content is the note to the owner.
func (d *decisionRun) addComment(ctx context.Context, content string, meta *issues_model.ModerationDecisionMeta) (*issues_model.Comment, error) {
	comment, err := issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
		Type:               issues_model.CommentTypeModerationDecision,
		Doer:               d.doer,
		Repo:               d.issue.Repo,
		Issue:              d.issue,
		Content:            content,
		ModerationDecision: meta,
	})
	if err != nil {
		return nil, fmt.Errorf("add decision comment: %w", err)
	}
	return comment, nil
}

// setDecision writes the case's decision fields, then its labels.
func (d *decisionRun) setDecision(ctx context.Context, reporterNote string) error {
	c := d.c
	if err := moderation_model.SetDecision(ctx, c.IssueID, d.in.Decision, "", reporterNote, d.doer.ID, d.now); err != nil {
		return fmt.Errorf("set decision: %w", err)
	}
	c.Decision, c.RemoveScope, c.ReporterNote, c.DecidedBy, c.DecidedUnix = d.in.Decision, "", reporterNote, d.doer.ID, d.now
	return syncDecisionLabels(ctx, d.issue, c, d.labels, d.doer)
}

// audit writes the decision's audit entry. Its summary never holds a note (foundations
// decisions 6): the notes are in the decision comment it points to.
func (d *decisionRun) audit(ctx context.Context, action moderation_model.AuditAction, summary string, commentID int64) error {
	c := d.c
	if err := moderation_model.InsertAudit(ctx, &moderation_model.Audit{
		ActorID:      d.doer.ID,
		ActorRole:    actorRole(d.doer),
		Action:       action,
		CaseIssueID:  c.IssueID,
		TargetUserID: c.TargetUserID,
		TargetRepoID: c.TargetRepoID,
		Reason:       c.Reason,
		Summary:      summary,
		CommentID:    commentID,
	}); err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	return nil
}
