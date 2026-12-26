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

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/git/gitcmd"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// The owner line's account status (CaseOwner.Status). Suspended and banned come with Story 3.
const OwnerWarned = "warned"

// CaseRef is another case, by its number in the cases repository.
type CaseRef struct {
	Index int64  `json:"index"`
	Link  string `json:"link"`
}

// CaseBanners is what the case page's banners need: why the case came back to its moderator,
// what it waits for, the sources deadline, a reopen, and a return to the queue after
// [moderation] ASSIGNMENT_TIMEOUT.
type CaseBanners struct {
	Attention    string             // a moderation_model.Attention* value, or ""
	Waiting      string             // moderation_model.WaitingOnOwner or WaitingOnAdmin, or ""
	DeadlineUnix timeutil.TimeStamp // the Request sources deadline; 0 if none
	Reopened     bool               // reopened after its last decision
	ReopenReason string             // the reopening moderator's reason, from the audit log
	// ReturnedAfterTimeout: nobody holds the case, and the last change of holder was the return
	// after ASSIGNMENT_TIMEOUT ("Returned to the queue after 48 hours").
	ReturnedAfterTimeout bool
}

// CaseOwner is the owner line: whose article the case is about (or, for a user case, the user)
// and a short summary of their record.
type CaseOwner struct {
	User             *user_model.User // the ghost user when the account was deleted
	Status           string           // OwnerWarned, or ""
	UpheldViolations int64
	ActiveWarnings   int64
	// Two markers for an article with earlier cases, for the page to choose from (the
	// case page's Plan A and Plan B). Both are false and 0 for a case that isn't about an article.
	RemovedBefore bool  // an earlier case on the article removed something, not overturned
	EarlierCases  int64 // the article's other closed cases, merged ones left out
}

// CaseSwitcher is the article's open cases, for "Case 1 of 3 on this article". Opening one
// is a plain link: it doesn't assign the case.
type CaseSwitcher struct {
	Position int         // this case's place in Cases, from 1; 0 when it is closed
	Cases    []*QueueRow // oldest first, this case included while it is open
}

// CaseSection is the reported part of the article as it was reported ("As reported") and the
// changes made to it since.
type CaseSection struct {
	Part      QueuePart
	CommitSHA string     // the revision the case was reported on
	HeadSHA   string     // the article's default branch now
	Lines     []CaseLine // the part at CommitSHA, with the README's line numbers
	Changes   []DiffHunk // CommitSHA → HeadSHA, for the part only
	// NotInReported: the part isn't in the reported revision (Change part moved the case onto a
	// heading added since): Lines is empty and Changes shows the part as added.
	NotInReported bool
	// SectionGone: the part isn't in the article now (its heading was removed or renamed):
	// Changes shows the part as removed. The case isn't moved; that is Change part's job.
	SectionGone bool
	Unchanged   bool
}

// CaseReport is one reporter's report on the case ("Show who and why").
type CaseReport struct {
	Reporter    *user_model.User // the ghost user when the account was deleted
	Explanation string           // the reporter's text: shown as plain text, never as Markdown
	CreatedUnix timeutil.TimeStamp
	CommitSHA   string                        // the revision the reporter saw; "" for a whole-article report
	Anchor      moderation_model.AnchorStatus // what the report points at
	Range       string                        // "start-end" of an exact passage, else ""
	Quote       string                        // the passage's text; a quote-only one is the reporter's
	Verdict     moderation_model.Verdict
	OnHold      bool // Story 2.7: listed, but not counted in Reporters
}

// CaseReports is "Reported by N users" and who they are.
type CaseReports struct {
	Reporters int64 // distinct reporters, reports on hold left out
	// Withheld: the case is about the doer's article, or the doer. Reporters stay anonymous to
	// the author, a moderator included, so Items is empty and only the count is given.
	Withheld bool
	Items    []*CaseReport // oldest first
}

// CaseView is the case page's data. Building it changes nothing: viewing a case doesn't
// clear its attention or restart its assignment timer.
type CaseView struct {
	Row        *QueueRow // the header: article, part, reason, High, status, assignee, CanAct…
	OpenedUnix timeutil.TimeStamp
	IsClosed   bool
	MergedInto *CaseRef // set when the case closed by being merged into another
	Banners    CaseBanners
	Owner      *CaseOwner // nil for a case about neither an article nor a user
	Switcher   CaseSwitcher
	// Section is nil when the article, its README or the reported revision can't be read;
	// ReportedMissing then says the reported revision is gone while the article isn't.
	Section         *CaseSection
	ReportedMissing bool
	Reports         CaseReports
	Parts           []ArticlePart // Change part's choices: the article's parts now
	CanChangePart   bool
	Decision        CaseDecision
	Sources         *CaseSources // nil unless sources are requested on the open case, and when Reports.Withheld
}

// CaseDecision is the decision box: whether the doer can decide the case, the decisions
// they can apply, and the case's current decision.
type CaseDecision struct {
	// CanDecide: the case is open, the doer can act on it, and they hold it or are a site
	// admin and it is escalated.
	CanDecide bool
	// Choices are the decisions the doer can apply: a site admin can't escalate, and sources
	// can be requested only once.
	Choices []string
	// Passages are Request sources' choices, in article order: the case's reported passages,
	// reports on hold left out. Empty when the doer can't decide, or the case has none (then
	// Request sources flags its part).
	Passages []DecisionPassage
	// DefaultDeadline is Request sources' default deadline (YYYY-MM-DD): today + 14 days.
	DefaultDeadline string
	// MinDeadline and MaxDeadline are the first and last deadlines Request sources accepts
	// (YYYY-MM-DD): tomorrow and today + 90 days. The three dates are in [time]
	// DEFAULT_UI_LOCATION, as checkDeadline's: the browser's date can be another day.
	MinDeadline string
	MaxDeadline string
	// CanRemoveSection: Remove can take the scope "section": the case's part is a section or
	// the introduction, and it is in the article now. The whole article can always be removed.
	CanRemoveSection bool
	// CanWarn: Remove can warn the owner: they are a person, not an organization, and the case
	// gave no warning in force yet.
	CanWarn bool
	// CanReopen: the case is closed, the doer can act on it, and ReopenCase would take it: not
	// merged nor closed with its article, no newer open case on its part for its reason, and no
	// other case removed the article.
	CanReopen bool
	Current   *CaseDecisionView
}

// DecisionPassage is a reported passage Request sources can flag. The quote is plain text.
type DecisionPassage struct {
	SubmissionID int64
	SectionTitle string // the heading of the part it's in now; "" for the introduction or a part gone since
	Quote        string
	Reports      int // the case's reports on it, held ones left out
}

// CaseDecisionView is the case's latest decision, from its decision comment. The notes are
// plain text: escape them, never render them as Markdown.
type CaseDecisionView struct {
	Decision     string
	By           *user_model.User // ghost when deleted
	CreatedUnix  timeutil.TimeStamp
	OwnerNote    string
	ReporterNote string
	AdminNote    string // Escalate's note to the site admin
}

// BuildCaseView gathers the case page's data for a moderator. It runs the same queries whatever
// the number of reports or open cases on the article, plus at most two reads of the README (the
// reported revision and the current one, one when they are the same) and, for a case opened by a
// whole-article report, one git rev-list.
func BuildCaseView(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, c *moderation_model.Case) (*CaseView, error) {
	view := &CaseView{OpenedUnix: issue.CreatedUnix, IsClosed: issue.IsClosed}
	if err := caseRowAndSwitcher(ctx, doer, issue, c, view); err != nil {
		return nil, err
	}

	audit, err := moderation_model.FindAuditByCase(ctx, c.IssueID)
	if err != nil {
		return nil, fmt.Errorf("find case audit: %w", err)
	}
	view.Banners = caseBanners(issue, c, view.Row, audit)
	if c.MergedIntoIssueID > 0 {
		into, err := issues_model.GetIssueByID(ctx, c.MergedIntoIssueID)
		if err != nil && !issues_model.IsErrIssueNotExist(err) {
			return nil, fmt.Errorf("get merged-into case: %w", err)
		} else if err == nil {
			view.MergedInto = &CaseRef{Index: into.Index, Link: CaseLink(into.Index)}
		}
	}

	if view.Owner, err = caseOwner(ctx, issue, c, view.Row); err != nil {
		return nil, err
	}

	reports, subs, err := caseReportsAndSubmissions(ctx, c)
	if err != nil {
		return nil, err
	}
	if view.Reports, err = caseReports(ctx, doer, c, view.Row, reports, subs); err != nil {
		return nil, err
	}
	if view.Row.Article != nil {
		if err := fillCaseSection(ctx, c, view.Row.Article.Repo, firstSubmission(reports, subs), subs, view); err != nil {
			return nil, err
		}
	}
	view.CanChangePart = !issue.IsClosed && view.Row.CanAct && view.Row.Article != nil && len(view.Parts) > 0
	if view.Decision, err = caseDecision(ctx, doer, issue, c, view.Row, audit); err != nil {
		return nil, err
	}
	// The quotes are the reporters': withheld from the article's author as the reports are. They
	// have their own view of the request, on the article page.
	if !view.Reports.Withheld {
		if view.Sources, err = caseSources(issue, c, audit, view.Decision.CanDecide, view.Parts); err != nil {
			return nil, err
		}
	}
	if view.Decision.CanDecide {
		view.Decision.Passages = casePassages(reports, subs, view.Parts)
		view.Decision.CanRemoveSection = slices.Contains(view.Decision.Choices, moderation_model.DecisionRemoved) &&
			c.SectionAnchor != moderation_model.SectionWholeArticle &&
			slices.ContainsFunc(view.Parts, func(p ArticlePart) bool { return p.ID == c.SectionAnchor })
		if slices.Contains(view.Decision.Choices, moderation_model.DecisionRemoved) {
			if view.Decision.CanWarn, err = canWarn(ctx, c); err != nil {
				return nil, err
			}
		}
	}
	return view, nil
}

// canWarn reports whether a decision on the case can warn its owner (decisionRun.checkWarn).
func canWarn(ctx context.Context, c *moderation_model.Case) (bool, error) {
	owner, err := caseOwnerUser(ctx, c)
	if err != nil || owner == nil || owner.IsOrganization() {
		return false, err
	}
	has, err := moderation_model.HasActiveWarningForCase(ctx, owner.ID, c.IssueID, timeutil.TimeStampNow())
	if err != nil {
		return false, fmt.Errorf("check earlier warning: %w", err)
	}
	if !has {
		return true, nil
	}
	return warnedBefore(ctx, c) // the earlier decision's warning, which Warn keeps
}

// partTitles returns the titles of the article's parts by id.
func partTitles(parts []ArticlePart) map[string]string {
	titles := make(map[string]string, len(parts))
	for _, p := range parts {
		titles[p.ID] = p.Title
	}
	return titles
}

// casePassages lists the case's reported passages, reports on hold left out, in article order.
// The submissions are those BuildCaseView loaded; parts are the article's parts now.
func casePassages(reports []*moderation_model.Report, subs []*moderation_model.Submission, parts []ArticlePart) []DecisionPassage {
	titles := partTitles(parts)
	counts := make(map[int64]int, len(reports))
	for _, r := range reports {
		if !r.OnHold {
			counts[r.SubmissionID]++
		}
	}
	passages := make([]*moderation_model.Submission, 0, len(subs))
	for _, s := range decidableSubmissions(reports, subs) {
		if isPassage(s) {
			passages = append(passages, s)
		}
	}
	slices.SortFunc(passages, func(a, b *moderation_model.Submission) int {
		return cmp.Or(cmp.Compare(a.SourceStart, b.SourceStart), cmp.Compare(a.ID, b.ID))
	})
	out := make([]DecisionPassage, 0, len(passages))
	for _, s := range passages {
		out = append(out, DecisionPassage{SubmissionID: s.ID, SectionTitle: titles[s.SectionAnchor], Quote: s.Quote, Reports: counts[s.ID]})
	}
	return out
}

// caseDecision builds the decision box. The current decision is the comment of the case's last
// decided or escalated audit entry, which the page has already read.
func caseDecision(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, c *moderation_model.Case, row *QueueRow, audit []*moderation_model.Audit) (CaseDecision, error) {
	now := time.Now()
	d := CaseDecision{
		DefaultDeadline: DefaultDeadline(now).Format(time.DateOnly),
		MinDeadline:     deadlineIn(now, MinDeadlineDays).Format(time.DateOnly),
		MaxDeadline:     deadlineIn(now, MaxDeadlineDays).Format(time.DateOnly),
	}
	d.CanDecide = !issue.IsClosed && row.CanAct && (row.IsMine || (c.NeedsAdmin && doer.IsAdmin))
	if d.CanDecide {
		d.Choices = DecisionChoices(doer, c, sourcesRequested(c, audit))
	}
	if issue.IsClosed && row.CanAct {
		err := checkReopenable(ctx, c)
		if err != nil && !errors.Is(err, ErrMerged) && !errors.Is(err, ErrOpenCaseExists) && !errors.Is(err, ErrArticleRemoved) {
			return d, err
		}
		d.CanReopen = err == nil
	}
	var commentID int64
	for _, a := range slices.Backward(audit) {
		if (a.Action == moderation_model.AuditDecided || a.Action == moderation_model.AuditEscalated) && a.CommentID > 0 {
			commentID = a.CommentID
			break
		}
	}
	if commentID == 0 {
		return d, nil
	}
	comment, err := issues_model.GetCommentByID(ctx, commentID)
	if issues_model.IsErrCommentNotExist(err) {
		return d, nil
	} else if err != nil {
		return d, fmt.Errorf("get decision comment: %w", err)
	}
	if err := comment.LoadPoster(ctx); err != nil {
		return d, fmt.Errorf("load decision comment's poster: %w", err)
	}
	view := &CaseDecisionView{By: comment.Poster, CreatedUnix: comment.CreatedUnix, OwnerNote: comment.Content}
	if meta := comment.CommentMetaData; meta != nil && meta.ModerationDecision != nil {
		view.Decision = meta.ModerationDecision.Decision
		view.ReporterNote = meta.ModerationDecision.ReporterNote
		view.AdminNote = meta.ModerationDecision.AdminNote
	}
	d.Current = view
	return d, nil
}

// caseRowAndSwitcher builds the header's row and the switcher's rows in one queueRows call: the
// case and the other open cases on its article.
func caseRowAndSwitcher(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, c *moderation_model.Case, view *CaseView) error {
	var open []*moderation_model.Case
	if c.TargetRepoID > 0 {
		var err error
		if open, err = moderation_model.FindOpenCasesByTargetRepo(ctx, c.TargetRepoID); err != nil {
			return fmt.Errorf("find the article's open cases: %w", err)
		}
	}
	ids := make([]int64, 0, len(open)+1)
	for _, o := range open {
		ids = append(ids, o.IssueID)
	}
	if !slices.Contains(ids, issue.ID) {
		ids = append(ids, issue.ID) // closed: in the header, not in the switcher
	}
	issues, err := issues_model.GetIssuesByIDs(ctx, ids, true)
	if err != nil {
		return fmt.Errorf("get the article's case issues: %w", err)
	}
	rows, err := queueRows(ctx, doer, issues)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Index == issue.Index {
			view.Row = row
		}
		if !row.IsClosed {
			view.Switcher.Cases = append(view.Switcher.Cases, row)
			if row.Index == issue.Index {
				view.Switcher.Position = len(view.Switcher.Cases)
			}
		}
	}
	if view.Row == nil {
		return fmt.Errorf("case issue %d has no row", issue.ID)
	}
	return nil
}

// caseBanners reads the banners from the case and its audit log (oldest entry first).
func caseBanners(issue *issues_model.Issue, c *moderation_model.Case, row *QueueRow, audit []*moderation_model.Audit) CaseBanners {
	b := CaseBanners{Attention: c.Attention}
	// The issue keeps its deadline after the case closes or is reopened: it holds only while
	// sources are requested.
	if !issue.IsClosed && sourcesRequested(c, audit) {
		b.DeadlineUnix = issue.DeadlineUnix
	}
	switch {
	case c.NeedsAdmin || c.WaitingOn == moderation_model.WaitingOnAdmin:
		b.Waiting = moderation_model.WaitingOnAdmin
	case c.WaitingOn == moderation_model.WaitingOnOwner:
		b.Waiting = moderation_model.WaitingOnOwner
	}
	if issue.IsClosed {
		b.Attention, b.Waiting = "", ""
	}
	b.Reopened = !issue.IsClosed && c.IsReexamining()
	for i := len(audit) - 1; b.Reopened && i >= 0; i-- {
		if audit[i].Action == moderation_model.AuditReopened {
			b.ReopenReason = audit[i].Summary
			break
		}
	}
	if row.Assignee != nil || issue.IsClosed {
		return b
	}
	// the last change of holder: a take, an assignment or a return
	for i := len(audit) - 1; i >= 0; i-- {
		switch audit[i].Action {
		case moderation_model.AuditTaken, moderation_model.AuditAssigned:
			return b
		case moderation_model.AuditReturnedToQueue:
			b.ReturnedAfterTimeout = audit[i].Summary == moderation_model.AuditSummaryTimeout
			return b
		}
	}
	return b
}

// caseOwner is the owner line: the article's owner, or the user a user case is about.
func caseOwner(ctx context.Context, issue *issues_model.Issue, c *moderation_model.Case, row *QueueRow) (*CaseOwner, error) {
	owner := &CaseOwner{}
	switch {
	case row.Article != nil:
		owner.User = row.Article.Owner
	case c.TargetUserID > 0:
		u, err := user_model.GetUserByID(ctx, c.TargetUserID)
		if user_model.IsErrUserNotExist(err) {
			u = user_model.NewGhostUser()
		} else if err != nil {
			return nil, fmt.Errorf("get the case's user: %w", err)
		}
		owner.User = u
	default:
		return nil, nil
	}
	if owner.User.ID > 0 {
		var err error
		if owner.ActiveWarnings, err = moderation_model.CountActiveWarnings(ctx, owner.User.ID, timeutil.TimeStampNow()); err != nil {
			return nil, fmt.Errorf("count active warnings: %w", err)
		}
		if owner.UpheldViolations, err = moderation_model.CountUpheldViolations(ctx, owner.User.ID); err != nil {
			return nil, fmt.Errorf("count upheld violations: %w", err)
		}
		if owner.ActiveWarnings > 0 {
			owner.Status = OwnerWarned
		}
	}
	if row.Article != nil {
		var err error
		if owner.RemovedBefore, err = moderation_model.HasPriorRemoval(ctx, c.TargetRepoID, issue.ID); err != nil {
			return nil, fmt.Errorf("check earlier removals: %w", err)
		}
		if owner.EarlierCases, err = moderation_model.CountEarlierCases(ctx, c.TargetRepoID, issue.ID); err != nil {
			return nil, fmt.Errorf("count earlier cases: %w", err)
		}
	}
	return owner, nil
}

// reportersWithheld reports whether the case is about the doer's article or the doer: then its
// reporters are withheld from them, on the page and in the article's highlights (reporters stay
// anonymous to the author, outline 1.10). A case the doer only reported isn't. articleOwnerID
// is 0 for a case that isn't about an article. Every place that names a case's reporters to a
// moderator checks this one rule.
func reportersWithheld(doer *user_model.User, c *moderation_model.Case, articleOwnerID int64) bool {
	return c.TargetUserID == doer.ID || (articleOwnerID != 0 && articleOwnerID == doer.ID)
}

// caseReportsAndSubmissions loads a case's reports, oldest first, and their submissions.
func caseReportsAndSubmissions(ctx context.Context, c *moderation_model.Case) ([]*moderation_model.Report, []*moderation_model.Submission, error) {
	reports, err := moderation_model.FindReportsByCase(ctx, c.IssueID)
	if err != nil {
		return nil, nil, fmt.Errorf("find case reports: %w", err)
	}
	subs, err := moderation_model.FindSubmissionsByCase(ctx, c.IssueID)
	if err != nil {
		return nil, nil, fmt.Errorf("find case submissions: %w", err)
	}
	return reports, subs, nil
}

// firstSubmission returns the submission of the case's first report (reports oldest first):
// the one that opened it. A case merged into another keeps its reports there, so the first may
// come from either. nil when the case has no report.
func firstSubmission(reports []*moderation_model.Report, subs []*moderation_model.Submission) *moderation_model.Submission {
	if len(reports) == 0 {
		return nil
	}
	for _, s := range subs {
		if s.ID == reports[0].SubmissionID {
			return s
		}
	}
	return nil
}

// caseReports lists the case's reports, with their reporters, explanations and passages.
func caseReports(ctx context.Context, doer *user_model.User, c *moderation_model.Case, row *QueueRow, reports []*moderation_model.Report, subs []*moderation_model.Submission) (CaseReports, error) {
	var ownerID int64
	if row.Article != nil {
		ownerID = row.Article.Repo.OwnerID
	}
	out := CaseReports{Reporters: row.Reporters, Withheld: reportersWithheld(doer, c, ownerID)}
	if out.Withheld || len(reports) == 0 {
		return out, nil
	}
	issueIDs := make([]int64, len(reports))
	userIDs := make([]int64, 0, len(reports))
	for i, r := range reports {
		issueIDs[i] = r.IssueID
		userIDs = append(userIDs, r.ReporterID)
	}
	// a report's explanation is its reason issue's content
	reasonIssues, err := issues_model.GetIssuesByIDs(ctx, issueIDs)
	if err != nil {
		return out, fmt.Errorf("get report issues: %w", err)
	}
	explanations := make(map[int64]string, len(reasonIssues))
	for _, ri := range reasonIssues {
		explanations[ri.ID] = ri.Content
	}
	users, err := user_model.GetUsersMapByIDs(ctx, userIDs)
	if err != nil {
		return out, fmt.Errorf("load reporters: %w", err)
	}
	subByID := make(map[int64]*moderation_model.Submission, len(subs))
	for _, s := range subs {
		subByID[s.ID] = s
	}
	out.Items = make([]*CaseReport, 0, len(reports))
	for _, r := range reports {
		item := &CaseReport{
			Reporter:    users[r.ReporterID],
			Explanation: explanations[r.IssueID],
			CreatedUnix: r.CreatedUnix,
			Verdict:     r.Verdict,
			OnHold:      r.OnHold,
		}
		if item.Reporter == nil {
			item.Reporter = user_model.NewGhostUser()
		}
		if s := subByID[r.SubmissionID]; s != nil {
			item.CommitSHA, item.Anchor, item.Quote = s.CommitSHA, s.AnchorStatus, s.Quote
			if s.AnchorStatus == moderation_model.AnchorExact {
				item.Range = strconv.FormatInt(s.SourceStart, 10) + "-" + strconv.FormatInt(s.SourceEnd, 10)
			}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// reportedCommit returns the revision a case was reported on: the commit of the submission that
// opened it (first), else the first submission with a commit. A whole-article report carries
// none: then it is the last commit of the default branch at the time of that submission (""
// when the branch has none that old), or the head when the case has no report.
//
// The time is git's committer date, and --before includes its bound: a commit made in the same
// second as the report counts as reported, and so does one made before the report and pushed
// after it.
func reportedCommit(ctx context.Context, gitRepo *git.Repository, head *git.Commit, first *moderation_model.Submission, subs []*moderation_model.Submission) (string, error) {
	if first != nil && first.CommitSHA != "" {
		return first.CommitSHA, nil
	}
	for _, s := range subs {
		if s.CommitSHA != "" {
			return s.CommitSHA, nil
		}
	}
	if first == nil {
		if len(subs) == 0 {
			return head.ID.String(), nil
		}
		first = subs[0]
	}
	out, _, err := gitcmd.NewCommand("rev-list", "--max-count=1").
		AddOptionFormat("--before=@%d", int64(first.CreatedUnix)).
		AddDynamicArguments(head.ID.String()).
		RunStdString(ctx, &gitcmd.RunOpts{Dir: gitRepo.Path})
	if err != nil {
		return "", fmt.Errorf("find the article's revision at the first report: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// readArticleRevision reads the README at a commit of the article. ok is false when the
// commit or its README is gone (removed history, a README too large to read).
func readArticleRevision(gitRepo *git.Repository, sha string) (raw []byte, ok bool, err error) {
	if sha == "" {
		return nil, false, nil
	}
	commit, err := gitRepo.GetCommit(sha)
	if errors.Is(err, util.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, fmt.Errorf("get commit %s: %w", sha, err)
	}
	raw, _, err = readArticleOf(commit)
	if errors.Is(err, ErrInvalidReport) {
		return nil, false, nil
	}
	return raw, err == nil, err
}

// fillCaseSection fills the reported part as reported, its changes since, and Change part's
// choices. An article without a README, a default branch or its git repository leaves them
// empty: the moderator can still act on the case.
func fillCaseSection(ctx context.Context, c *moderation_model.Case, repo *repo_model.Repository, first *moderation_model.Submission, subs []*moderation_model.Submission, view *CaseView) error {
	a, err := openCaseArticle(ctx, repo, first, subs)
	if errors.Is(err, util.ErrNotExist) {
		return nil // nothing to show
	} else if err != nil {
		return err
	}
	defer a.gitRepo.Close()
	gitRepo, head, sha := a.gitRepo, a.head, a.reportedSHA
	headRaw, headOK, err := readArticleRevision(gitRepo, head.ID.String())
	if err != nil {
		return err
	}
	// nothing changed since the report (a fresh case): the same README, read and parsed once
	reportedRaw, reportedOK := headRaw, headOK
	if sha != head.ID.String() {
		if reportedRaw, reportedOK, err = readArticleRevision(gitRepo, sha); err != nil {
			return err
		}
	}
	var headLines, reportedLines *articleLines
	if headOK {
		headBlocks := markdown.SourceBlocks(ctx, headRaw)
		headLines = newArticleLines(headRaw, headBlocks)
		view.Parts = ArticleParts(headBlocks)
		if sha == head.ID.String() {
			reportedLines = headLines
		}
	}
	if !reportedOK {
		view.ReportedMissing = true
		return nil
	}

	section := &CaseSection{Part: view.Row.Part, CommitSHA: sha, HeadSHA: head.ID.String()}
	if reportedLines == nil {
		reportedLines = newArticleLines(reportedRaw, markdown.SourceBlocks(ctx, reportedRaw))
	}
	before, inReported := reportedLines.part(c.SectionAnchor)
	section.NotInReported = !inReported
	section.Lines = reportedLines.markHeadings(before)
	if section.Lines == nil {
		section.Lines = []CaseLine{}
	}
	view.Section = section
	if headLines == nil {
		// the README now can't be read (too large): neither gone nor changed, as far as we know
		return nil
	}
	after, inHead := headLines.part(c.SectionAnchor)
	section.SectionGone = !inHead
	section.Changes = lineDiff(before, after, diffContext)
	section.Unchanged = inReported && inHead && len(section.Changes) == 0
	return nil
}
