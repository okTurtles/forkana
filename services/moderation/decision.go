// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/globallock"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
	repo_service "code.gitea.io/gitea/services/repository"
)

// MaxNoteLength is the most characters a decision's note can have.
const MaxNoteLength = 2000

// Request sources' deadline: DefaultDeadlineDays from today when none is given, and from
// MinDeadlineDays to MaxDeadlineDays away. A deadline is the end of a day, in [time] DEFAULT_UI_LOCATION.
const (
	MinDeadlineDays     = 1 // tomorrow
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
	ErrBadScope             = util.NewInvalidArgumentErrorf("remove needs a scope this case can take: section or article")
	ErrBadOwnerAction       = util.NewInvalidArgumentErrorf("the action on the owner can't be applied")
)

// The action on the owner under Remove (DecisionInput.OwnerAction). Suspend and ban come with
// Story 3.
const (
	OwnerActionNone = "none"
	OwnerActionWarn = "warn"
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
	// RemoveScope is what Remove removes: moderation_model.RemoveSection (the case's part, by a
	// commit) or RemoveArticle (the whole article, a tombstone). Required for Remove.
	RemoveScope string
	// OwnerAction is the action on the owner under Remove: OwnerActionNone ("" too) or
	// OwnerActionWarn. Only Remove takes one.
	OwnerAction string
}

// DecisionResult is what ApplyDecision did.
type DecisionResult struct {
	Case   *moderation_model.Case
	Issue  *issues_model.Issue
	Closed bool // the decision closed the case
	// ClosedCases are the other cases the decision closed (a whole-article removal).
	ClosedCases []CaseRef
	// CommitSHA is the commit that removed the section (Remove this section).
	CommitSHA string
	// ReportIssueIDs are the reason issues the decision gave a verdict to.
	ReportIssueIDs []int64
	Mine           int // the doer's open cases after the decision
	RoomLeft       int // cases the doer can still take
	// reindex are the issues closed with the article, and their reason issues
	reindex []int64
}

// decisionsNow are the decisions ApplyDecision applies, in the decision box's order.
var decisionsNow = []string{
	moderation_model.DecisionDismissed,
	moderation_model.DecisionResolved,
	moderation_model.DecisionSourcesRequested,
	moderation_model.DecisionRemoved,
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
// choices. A site admin can't escalate, sources can be requested only once (requested, from
// sourcesRequested), and only a case about an article can remove something or need sources.
func DecisionChoices(doer *user_model.User, c *moderation_model.Case, requested bool) []string {
	return slices.DeleteFunc(decisionsFor(doer), func(d string) bool {
		return (d == moderation_model.DecisionSourcesRequested && (requested || c.TargetRepoID == 0)) ||
			(d == moderation_model.DecisionRemoved && c.TargetRepoID == 0)
	})
}

// sourcesRequested reports whether the case's sources were requested since it was opened or
// last reopened: its latest decision is Request sources, or it is escalated and the last
// decision before the escalation was. audit is the case's log, oldest first; only an escalated
// case reads it.
func sourcesRequested(c *moderation_model.Case, audit []*moderation_model.Audit) bool {
	if c.Decision == moderation_model.DecisionSourcesRequested {
		return true
	}
	if c.Decision != moderation_model.DecisionEscalated {
		return false
	}
	for _, a := range slices.Backward(audit) {
		switch a.Action {
		case moderation_model.AuditReopened:
			return false
		case moderation_model.AuditDecided:
			return a.Summary == moderation_model.DecisionSourcesRequested
		}
	}
	return false
}

// loadSourcesRequested is sourcesRequested, reading the audit log only for an escalated case.
func loadSourcesRequested(ctx context.Context, c *moderation_model.Case) (bool, error) {
	if c.Decision != moderation_model.DecisionEscalated {
		return sourcesRequested(c, nil), nil
	}
	audit, err := moderation_model.FindAuditByCase(ctx, c.IssueID)
	if err != nil {
		return false, fmt.Errorf("find case audit: %w", err)
	}
	return sourcesRequested(c, audit), nil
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
//   - Remove upholds the reports, as Resolved does, and can warn the owner (Warn: a warning
//     sanction and its warned audit entry; not on an organization's article until Story 3
//     says who is warned). It removes the case's part or the whole
//     article. This section is a commit by the moderation organization that deletes the part
//     (removeSection), made before the transaction; the whole article becomes a moderation
//     tombstone, and the article's other open cases close with it (article-removed). After a
//     Request sources whose deadline passed, the case ends as removed-after-deadline.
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
// ErrBadScope, ErrBadOwnerAction, ErrBadDeadline, ErrBadPassages), then ErrAlreadyRequested,
// ErrAlreadyWarned, ErrSectionGone, ErrArticleTooLarge and ErrStale.
// Everything is written in one transaction, under the article's lock then the case's: a refused
// decision writes nothing. Remove this section is the exception: its commit is made first,
// after the same checks under both locks, and stays if the transaction then fails (logged).
// The reporters whose outcome changed and the owner, when the decision concerns them, get a
// notification in the same transaction (decisionRun.notify). The cases repository is unwatched:
// nobody else is told.
func ApplyDecision(ctx context.Context, doer *user_model.User, caseIssueID int64, in DecisionInput) (*DecisionResult, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return nil, err
	}
	in.OwnerNote = strings.TrimSpace(in.OwnerNote)
	in.ReporterNote = strings.TrimSpace(in.ReporterNote)
	in.AdminNote = strings.TrimSpace(in.AdminNote)
	in.RemoveScope = strings.TrimSpace(in.RemoveScope)
	in.OwnerAction = strings.TrimSpace(in.OwnerAction)
	if in.Decision == moderation_model.DecisionRemoved && in.OwnerAction == "" {
		in.OwnerAction = OwnerActionNone
	}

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

	// The case's lock, held from the first check to the end of the transaction: nothing else
	// on the case (a return, an unassign, Assign to…) can come between the section's commit
	// and the decision.
	release, err := globallock.Lock(ctx, assignLockKey(caseIssueID))
	if err != nil {
		return nil, fmt.Errorf("lock the case: %w", err)
	}
	defer release()

	// Remove this section: the commit, before the transaction. The decision's checks run first,
	// under the locks, so a refused decision leaves no commit behind; the transaction checks
	// them again.
	var commitSHA string
	if in.Decision == moderation_model.DecisionRemoved && in.RemoveScope == moderation_model.RemoveSection {
		d, err := prepareDecision(ctx, doer, caseIssueID, in)
		if err != nil {
			return nil, err
		}
		if commitSHA, err = removeSection(ctx, d.c); err != nil {
			return nil, err
		}
	}

	var result *DecisionResult
	err = db.WithTx(ctx, func(ctx context.Context) error {
		result = nil
		d, err := prepareDecision(ctx, doer, caseIssueID, in) // again, under the locks
		if err != nil {
			return err
		}
		issue := d.issue
		if err := issue.LoadRepo(ctx); err != nil {
			return fmt.Errorf("load cases repository: %w", err)
		}
		if d.labels, err = coreLabelsByName(ctx, issue.Repo.OwnerID); err != nil {
			return err
		}
		if err := d.notices.track(ctx, caseIssueID); err != nil {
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
		if err != nil {
			return err
		}
		return d.notify(ctx)
	})
	if err != nil {
		if commitSHA != "" {
			// The one step that isn't undone: a retry finds the section gone.
			log.Error("ApplyDecision: case %d: commit %s removed the section, then the decision failed: %v", caseIssueID, commitSHA, err)
		}
		return nil, err
	}
	result.CommitSHA = commitSHA

	issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	for _, id := range slices.Concat(result.ReportIssueIDs, result.reindex) {
		issue_indexer.UpdateIssueIndexer(ctx, id)
	}
	// The decision is applied: a failed count leaves the counts at zero, not an error.
	counts, err := assignResult(ctx, doer, nil)
	if err != nil {
		log.Error("ApplyDecision: case %d: count the doer's cases: %v", caseIssueID, err)
		return result, nil
	}
	result.Mine, result.RoomLeft = counts.Mine, counts.RoomLeft
	return result, nil
}

// prepareDecision reads the case and runs the decision's checks, in the refusal order. It
// writes nothing.
func prepareDecision(ctx context.Context, doer *user_model.User, caseIssueID int64, in DecisionInput) (*decisionRun, error) {
	issue, c, err := getCaseIssue(ctx, caseIssueID)
	if err != nil {
		return nil, err
	}
	if err := checkCanDecide(ctx, doer, issue, c); err != nil {
		return nil, err
	}
	if err := validateDecision(doer, in); err != nil {
		return nil, err
	}
	d := &decisionRun{doer: doer, issue: issue, c: c, in: in, now: timeutil.TimeStampNow()}
	if d.requested, err = loadSourcesRequested(ctx, c); err != nil {
		return nil, err
	}
	if err := d.checkCaseFields(ctx); err != nil {
		return nil, err
	}
	return d, nil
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
		if in.OwnerAction != "" {
			return ErrBadOwnerAction
		}
		return nil
	}
	if in.OwnerNote == "" {
		return ErrOwnerNoteRequired
	}
	if in.Decision == moderation_model.DecisionDismissed && in.ReporterNote == "" {
		return ErrReporterNoteRequired
	}
	if in.Decision != moderation_model.DecisionRemoved {
		if in.OwnerAction != "" {
			return ErrBadOwnerAction
		}
		return nil
	}
	if in.RemoveScope != moderation_model.RemoveSection && in.RemoveScope != moderation_model.RemoveArticle {
		return ErrBadScope
	}
	if in.OwnerAction != OwnerActionNone && in.OwnerAction != OwnerActionWarn {
		return ErrBadOwnerAction // suspend and ban come with Story 3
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
	// requested: the case's sources were already requested (sourcesRequested)
	requested bool
	// keepWarning: Remove with Warn on a reopened case whose earlier decision warned too, whose
	// warning is still in force: it stays, and no second one is given
	keepWarning bool
	// Request sources: the checked deadline and the blocks to flag
	deadline timeutil.TimeStamp
	blocks   []moderation_model.FlaggedBlock
	// for notify: the decision's comment (nil for Escalate), the comment of the decision it
	// supersedes, if any, and the outcomes before it
	comment *issues_model.Comment
	prior   *issues_model.Comment
	notices decisionNotices
}

// checkCaseFields checks the fields that depend on the case, after validateDecision, then the
// case's state for the decision. It writes nothing.
func (d *decisionRun) checkCaseFields(ctx context.Context) error {
	if d.in.Decision == moderation_model.DecisionRemoved {
		if d.c.TargetRepoID == 0 {
			return ErrBadDecision // nothing to remove
		}
		// The whole article can't be removed as a section; the introduction can.
		if d.in.RemoveScope == moderation_model.RemoveSection && d.c.SectionAnchor == moderation_model.SectionWholeArticle {
			return ErrBadScope
		}
		if d.in.OwnerAction == OwnerActionWarn {
			return d.checkWarn(ctx)
		}
		return nil
	}
	if d.in.Decision != moderation_model.DecisionSourcesRequested {
		return nil
	}
	if d.c.TargetRepoID == 0 {
		return ErrBadDecision // no article to source
	}
	deadline, err := checkDeadline(d.in.Deadline, d.now.AsTime())
	if err != nil {
		return err
	}
	blocks, err := flaggedBlocks(ctx, d.c, d.in.Passages)
	if err != nil {
		return err
	}
	if d.requested {
		return ErrAlreadyRequested
	}
	d.deadline, d.blocks = deadline, blocks
	return nil
}

// checkWarn checks that Warn can apply: the case's owner is a person (who an organization's
// warning goes to is Story 3's), and the case gave no warning in force yet (ErrAlreadyWarned,
// after the fields).
func (d *decisionRun) checkWarn(ctx context.Context) error {
	owner, err := caseOwnerUser(ctx, d.c)
	if err != nil {
		return err
	}
	if owner == nil || owner.IsOrganization() {
		return ErrBadOwnerAction
	}
	has, err := moderation_model.HasActiveWarningForCase(ctx, owner.ID, d.c.IssueID, d.now)
	if err != nil {
		return fmt.Errorf("check earlier warning: %w", err)
	}
	if !has {
		return nil
	}
	if d.keepWarning, err = warnedBefore(ctx, d.c); err != nil {
		return err
	}
	if !d.keepWarning {
		return ErrAlreadyWarned
	}
	return nil
}

// warnedBefore reports whether the decision a reopened case's new decision supersedes was Remove
// with Warn: the warning in force is that decision's, which a new Remove with Warn keeps.
func warnedBefore(ctx context.Context, c *moderation_model.Case) (bool, error) {
	prior, err := priorDecision(ctx, c)
	if err != nil || prior == nil {
		return false, err
	}
	was := prior.CommentMetaData.ModerationDecision
	return was.Decision == moderation_model.DecisionRemoved && was.OwnerAction == OwnerActionWarn, nil
}

// caseOwnerUser returns who a case's warning would go to: the article's owner, or the user a
// user case is about. nil when the account is gone.
func caseOwnerUser(ctx context.Context, c *moderation_model.Case) (*user_model.User, error) {
	if c.TargetUserID == 0 {
		return nil, nil
	}
	u, err := user_model.GetUserByID(ctx, c.TargetUserID)
	if user_model.IsErrUserNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("get the case's owner: %w", err)
	}
	return u, nil
}

// endOfDay returns the last second of t's day, in t's location.
func endOfDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 23, 59, 59, 0, t.Location())
}

// deadlineIn returns the deadline a number of days after now: the end of that day, in [time]
// DEFAULT_UI_LOCATION. The decision box's dates and checkDeadline both count the days with it.
func deadlineIn(now time.Time, days int) time.Time {
	return endOfDay(now.In(setting.DefaultUILocation).AddDate(0, 0, days))
}

// DefaultDeadline returns Request sources' default deadline, DefaultDeadlineDays from now.
func DefaultDeadline(now time.Time) time.Time {
	return deadlineIn(now, DefaultDeadlineDays)
}

// checkDeadline returns Request sources' deadline: DefaultDeadline when none is given. A given
// one must be after today and at most MaxDeadlineDays away.
func checkDeadline(deadline timeutil.TimeStamp, now time.Time) (timeutil.TimeStamp, error) {
	if deadline == 0 {
		return timeutil.TimeStamp(DefaultDeadline(now).Unix()), nil
	}
	// any time of the first day is accepted
	if int64(deadline) <= deadlineIn(now, MinDeadlineDays-1).Unix() || int64(deadline) > deadlineIn(now, MaxDeadlineDays).Unix() {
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
	// On a reopened case, the decision this one supersedes, and the verdicts it gave: the new
	// decision gives its own verdict to those it changes. A report already given this verdict
	// is left as it is. Reports closed with an article stay closed.
	prior, err := priorDecision(ctx, c)
	if err != nil {
		return nil, err
	}
	from := []moderation_model.Verdict{moderation_model.VerdictPending}
	if prior != nil {
		from = append(from, oppositeVerdict(verdict))
	}
	reportIssueIDs, err := d.giveVerdicts(ctx, verdict, from, prior != nil)
	if err != nil {
		return nil, err
	}
	if err := detachHeldReports(ctx, d.doer, d.issue); err != nil {
		return nil, err
	}
	// Warn, under Remove: the case's lock keeps a second warning from it out. A kept warning
	// isn't given again.
	if d.in.Decision == moderation_model.DecisionRemoved && d.in.OwnerAction == OwnerActionWarn && !d.keepWarning {
		if _, err := issueWarningInTx(ctx, d.doer, c, 0, d.now.AsTime()); err != nil {
			return nil, err
		}
	}

	meta := &issues_model.ModerationDecisionMeta{Decision: d.in.Decision, ReporterNote: d.in.ReporterNote}
	if d.in.Decision == moderation_model.DecisionRemoved {
		meta.Scope, meta.OwnerAction, meta.WarningKept = d.in.RemoveScope, d.in.OwnerAction, d.keepWarning
	}
	setReversed(meta, moderation_model.DecisionOf(prior))
	comment, err := d.addComment(ctx, d.in.OwnerNote, meta)
	if err != nil {
		return nil, err
	}
	d.comment, d.prior = comment, prior
	if prior != nil {
		if err := d.supersede(ctx, prior); err != nil {
			return nil, err
		}
	}
	if resolution := d.resolution(); resolution != "" {
		if err := moderation_model.SetResolution(ctx, c.IssueID, resolution); err != nil {
			return nil, fmt.Errorf("set resolution: %w", err)
		}
		c.Resolution = resolution
	} else if c.Resolution != "" {
		// the earlier decision's resolution (sources-added…) no longer holds
		if err := d.clearResolution(ctx); err != nil {
			return nil, err
		}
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
	result := &DecisionResult{Case: c, Issue: issue, Closed: true, ReportIssueIDs: reportIssueIDs}
	if d.in.Decision == moderation_model.DecisionRemoved && d.in.RemoveScope == moderation_model.RemoveArticle {
		if err := d.removeArticle(ctx, result); err != nil {
			return nil, err
		}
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
	return result, nil
}

// priorDecision returns the decision comment that a new decision on a reopened case supersedes:
// the last decision that closed the case before its last reopen, when none has closed it since.
// nil when the case wasn't reopened, or was decided again since. The audit log orders them.
func priorDecision(ctx context.Context, c *moderation_model.Case) (*issues_model.Comment, error) {
	if c.ReopenedCount == 0 {
		return nil, nil
	}
	audit, err := moderation_model.FindAuditByCase(ctx, c.IssueID)
	if err != nil {
		return nil, fmt.Errorf("find case audit: %w", err)
	}
	reopened := false
	for _, a := range slices.Backward(audit) {
		switch {
		case a.Action == moderation_model.AuditReopened:
			reopened = true
		case a.Action == moderation_model.AuditDecided && a.CommentID > 0 && a.Summary != moderation_model.DecisionSourcesRequested:
			if !reopened {
				return nil, nil // decided again since the reopen
			}
			comment, err := issues_model.GetCommentByID(ctx, a.CommentID)
			if issues_model.IsErrCommentNotExist(err) {
				return nil, nil
			} else if err != nil {
				return nil, fmt.Errorf("get the earlier decision: %w", err)
			}
			if comment.CommentMetaData == nil || comment.CommentMetaData.ModerationDecision == nil {
				return nil, nil
			}
			return comment, nil
		}
	}
	return nil, nil
}

// supersede marks the reopened case's earlier decision as superseded. What the earlier decision
// did and the new one doesn't do is reversed, each effect on its own: the case's active
// sanctions are overturned unless the new decision is Remove with Warn too, and a moderation
// tombstone is lifted unless it removes the whole article again. A removal no longer upheld
// stops counting on the owner's record (HasPriorRemoval and CountUpheldViolations go by the
// case's decision, now the new one). A removed section isn't put back: the owner restores it
// from the history.
func (d *decisionRun) supersede(ctx context.Context, prior *issues_model.Comment) error {
	if err := issues_model.SetModerationDecisionSuperseded(ctx, prior); err != nil {
		return fmt.Errorf("supersede the earlier decision: %w", err)
	}
	was := prior.CommentMetaData.ModerationDecision
	if was.Decision != moderation_model.DecisionRemoved {
		return nil
	}
	removes := d.in.Decision == moderation_model.DecisionRemoved
	reversed := false
	if !removes || d.in.OwnerAction != OwnerActionWarn {
		n, err := moderation_model.OverturnCaseSanctions(ctx, d.c.IssueID)
		if err != nil {
			return fmt.Errorf("overturn sanctions: %w", err)
		}
		reversed = n > 0
	}
	if was.Scope == moderation_model.RemoveArticle && (!removes || d.in.RemoveScope != moderation_model.RemoveArticle) {
		repo, err := repo_model.GetRepositoryByID(ctx, d.c.TargetRepoID)
		if err != nil && !repo_model.IsErrRepoNotExist(err) {
			return fmt.Errorf("get case article: %w", err)
		}
		// an author's tombstone, made since, stays
		if err == nil && repo.IsModerationTombstone() {
			if err := repo_service.RestoreTombstonedRepository(ctx, repo); err != nil {
				return err
			}
			reversed = true
		}
	}
	if !removes || reversed {
		return d.audit(ctx, moderation_model.AuditOverturned, "to:"+d.in.Decision, 0)
	}
	return nil
}

// clearResolution removes the case's resolution and its label.
func (d *decisionRun) clearResolution(ctx context.Context) error {
	c := d.c
	if label := d.labels["resolution/"+c.Resolution]; label != nil && issues_model.HasIssueLabel(ctx, d.issue.ID, label.ID) {
		if err := issues_model.DeleteIssueLabel(ctx, d.issue, label, d.doer); err != nil {
			return fmt.Errorf("remove label %q: %w", label.Name, err)
		}
	}
	if err := moderation_model.SetResolution(ctx, c.IssueID, ""); err != nil {
		return fmt.Errorf("clear resolution: %w", err)
	}
	c.Resolution = ""
	return nil
}

// resolution returns how a decision that closes the case ends it, "" for none: a case whose
// sources were requested ends as sources-added when the owner fixed it (Resolved), and as
// removed-after-deadline when it is removed once the deadline has passed.
func (d *decisionRun) resolution() string {
	if !d.requested {
		return ""
	}
	switch {
	case d.in.Decision == moderation_model.DecisionResolved:
		return moderation_model.ResolutionSourcesAdded
	case d.in.Decision == moderation_model.DecisionRemoved && d.issue.DeadlineUnix > 0 && d.issue.DeadlineUnix < d.now:
		return moderation_model.ResolutionRemovedAfterDeadline
	}
	return ""
}

// removeArticle turns the case's article into a moderation tombstone and closes the article's
// other open cases with it. An article its author already tombstoned stays the author's: the
// removal is only recorded. An article that is gone is only recorded too.
func (d *decisionRun) removeArticle(ctx context.Context, result *DecisionResult) error {
	repo, err := repo_model.GetRepositoryByID(ctx, d.c.TargetRepoID)
	if err != nil && !repo_model.IsErrRepoNotExist(err) {
		return fmt.Errorf("get case article: %w", err)
	} else if err == nil {
		// TombstoneRepository's own transaction nests in the decision's.
		if err := repo_service.TombstoneRepository(ctx, repo, repo_model.TombstoneByModeration); err != nil {
			return err
		}
	}
	others, err := moderation_model.FindOpenCasesByTargetRepo(ctx, d.c.TargetRepoID)
	if err != nil {
		return fmt.Errorf("find the article's open cases: %w", err)
	}
	for _, other := range others {
		if other.IssueID == d.c.IssueID {
			continue
		}
		ref, reindex, err := d.closeWithArticle(ctx, other)
		if err != nil {
			return err
		}
		result.ClosedCases = append(result.ClosedCases, ref)
		result.reindex = append(result.reindex, reindex...)
	}
	return nil
}

// closeWithArticle closes another open case of the removed article, without a decision of its
// own: its pending reports are closed (the reporters are told the article was removed, with no
// outcome label), its held reports are detached, and it ends as article-removed. The article's
// lock is held, so no report can open or join a case meanwhile; the other case's own lock isn't
// taken, and its actions check that it is open under theirs. It returns the case and the issues
// it closed.
func (d *decisionRun) closeWithArticle(ctx context.Context, other *moderation_model.Case) (CaseRef, []int64, error) {
	otherIssue, err := issues_model.GetIssueByID(ctx, other.IssueID)
	if err != nil {
		return CaseRef{}, nil, fmt.Errorf("get case issue %d: %w", other.IssueID, err)
	}
	if err := otherIssue.LoadRepo(ctx); err != nil {
		return CaseRef{}, nil, fmt.Errorf("load cases repository: %w", err)
	}
	reports, err := moderation_model.FindDecidableReports(ctx, other.IssueID)
	if err != nil {
		return CaseRef{}, nil, fmt.Errorf("find pending reports: %w", err)
	}
	if err := d.notices.track(ctx, other.IssueID); err != nil {
		return CaseRef{}, nil, err
	}
	requested, err := loadSourcesRequested(ctx, other)
	if err != nil {
		return CaseRef{}, nil, err
	}
	if requested {
		if err := endSourceRequest(ctx, other.IssueID); err != nil {
			return CaseRef{}, nil, err
		}
	}
	closed := []int64{other.IssueID}
	if len(reports) > 0 {
		ids := make([]int64, len(reports))
		for i, r := range reports {
			ids[i] = r.IssueID
		}
		if _, err := moderation_model.SetReportVerdicts(ctx, other.IssueID, []moderation_model.Verdict{moderation_model.VerdictPending}, moderation_model.VerdictClosed, d.doer.ID, d.now); err != nil {
			return CaseRef{}, nil, fmt.Errorf("close reports: %w", err)
		}
		reportIssues, err := issues_model.GetIssuesByIDs(ctx, ids)
		if err != nil {
			return CaseRef{}, nil, fmt.Errorf("get reason issues: %w", err)
		}
		for _, reportIssue := range reportIssues {
			if reportIssue.IsClosed {
				continue
			}
			if _, err := issues_model.CloseIssue(ctx, reportIssue, d.doer); err != nil {
				return CaseRef{}, nil, fmt.Errorf("close reason issue %d: %w", reportIssue.ID, err)
			}
		}
		closed = append(closed, ids...)
	}
	if err := detachHeldReports(ctx, d.doer, otherIssue); err != nil {
		return CaseRef{}, nil, err
	}
	if other.NeedsAdmin {
		if err := moderation_model.SetNeedsAdmin(ctx, other.IssueID, false); err != nil {
			return CaseRef{}, nil, fmt.Errorf("clear needs-admin: %w", err)
		}
		other.NeedsAdmin = false
	}
	if err := moderation_model.SetResolution(ctx, other.IssueID, moderation_model.ResolutionArticleRemoved); err != nil {
		return CaseRef{}, nil, fmt.Errorf("set resolution: %w", err)
	}
	other.Resolution = moderation_model.ResolutionArticleRemoved
	if err := syncDecisionLabels(ctx, otherIssue, other, d.labels, d.doer); err != nil {
		return CaseRef{}, nil, err
	}
	if err := moderation_model.StopWaiting(ctx, other.IssueID); err != nil {
		return CaseRef{}, nil, fmt.Errorf("stop waiting: %w", err)
	}
	if err := moderation_model.InsertAudit(ctx, &moderation_model.Audit{
		ActorID:      d.doer.ID,
		ActorRole:    actorRole(d.doer),
		Action:       moderation_model.AuditClosedWithArticle,
		CaseIssueID:  other.IssueID,
		TargetUserID: other.TargetUserID,
		TargetRepoID: other.TargetRepoID,
		Reason:       other.Reason,
		Summary:      "by:" + strconv.FormatInt(d.c.IssueID, 10),
	}); err != nil {
		return CaseRef{}, nil, fmt.Errorf("insert audit entry: %w", err)
	}
	if _, err := issues_model.CloseIssue(ctx, otherIssue, d.doer); err != nil {
		return CaseRef{}, nil, fmt.Errorf("close case %d: %w", other.IssueID, err)
	}
	return CaseRef{Index: otherIssue.Index, Link: CaseLink(otherIssue.Index)}, closed, nil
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
	d.comment = comment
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

// oppositeVerdict returns the other verdict of a decided report.
func oppositeVerdict(v moderation_model.Verdict) moderation_model.Verdict {
	if v == moderation_model.VerdictUpheld {
		return moderation_model.VerdictDismissed
	}
	return moderation_model.VerdictUpheld
}

// giveVerdicts sets the verdict of the case's reports not on hold whose verdict is one of from
// (pending, and on a reopened case the other verdict), labels their reason issues with their
// outcome and closes them, and returns their ids. On a re-decision (reverdict), a reason issue
// an earlier decision closed is reopened first, so it closes again with the new outcome.
func (d *decisionRun) giveVerdicts(ctx context.Context, verdict moderation_model.Verdict, from []moderation_model.Verdict, reverdict bool) ([]int64, error) {
	reports, err := moderation_model.FindReportsWithVerdicts(ctx, d.c.IssueID, from)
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
	if _, err := moderation_model.SetReportVerdicts(ctx, d.c.IssueID, from, verdict, d.doer.ID, d.now); err != nil {
		return nil, fmt.Errorf("set verdicts: %w", err)
	}
	reportIssues, err := issues_model.GetIssuesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("get reason issues: %w", err)
	}
	for _, reportIssue := range reportIssues {
		if reverdict && reportIssue.IsClosed {
			if _, err := issues_model.ReopenIssue(ctx, reportIssue, d.doer); err != nil {
				return nil, fmt.Errorf("reopen reason issue %d: %w", reportIssue.ID, err)
			}
		}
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

// detachHeldReports removes a case's dependency on its held reports' reason issues, which stay
// open and pending once the verdicts are given (Story 2.7), so the case can close. The
// dependency is only the cases repository's close guard (foundations decisions, structure);
// moderation_report.case_issue_id still links them to the case.
func detachHeldReports(ctx context.Context, doer *user_model.User, caseIssue *issues_model.Issue) error {
	reports, err := moderation_model.FindReportsByCase(ctx, caseIssue.ID)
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
		if err := detachReport(ctx, doer, caseIssue, reportIssue); err != nil {
			return fmt.Errorf("detach held report %d: %w", reportIssue.ID, err)
		}
	}
	return nil
}

// detachReport removes a case's dependency on a reason issue, if it has one: a held report's is
// gone once the case was decided, also after a reopen. RemoveIssueDependency can't be left to
// find out: its error rolls the caller's transaction back, even when the caller ignores it.
func detachReport(ctx context.Context, doer *user_model.User, caseIssue, reportIssue *issues_model.Issue) error {
	exists, err := db.GetEngine(ctx).Where("issue_id = ? AND dependency_id = ?", caseIssue.ID, reportIssue.ID).Exist(new(issues_model.IssueDependency))
	if err != nil || !exists {
		return err
	}
	return issues_model.RemoveIssueDependency(ctx, doer, caseIssue, reportIssue, issues_model.DependencyTypeBlockedBy)
}

// addComment adds the decision to the case's timeline. Content is the note to the owner.
func (d *decisionRun) addComment(ctx context.Context, content string, meta *issues_model.ModerationDecisionMeta) (*issues_model.Comment, error) {
	section := d.c.SectionAnchor // a copy: the case can still move
	meta.SectionAnchor, meta.SectionTitle = &section, d.c.SectionTitle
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
	var scope string
	if d.in.Decision == moderation_model.DecisionRemoved {
		scope = d.in.RemoveScope
	}
	if err := moderation_model.SetDecision(ctx, c, d.in.Decision, scope, reporterNote, d.doer.ID, d.now); err != nil {
		return fmt.Errorf("set decision: %w", err)
	}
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
