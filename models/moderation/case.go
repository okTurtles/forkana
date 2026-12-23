// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/modules/timeutil"

	"xorm.io/builder"
)

// CaseKind is what a case is about. It is authoritative; the kind/* label mirrors it.
type CaseKind string

const (
	CaseKindArticle CaseKind = "article"
	CaseKindFork    CaseKind = "fork"
	CaseKindUser    CaseKind = "user"
	CaseKindSubject CaseKind = "subject"
)

// Case decisions, stored in Case.Decision; the decision/* label of the same name mirrors it.
const (
	DecisionDismissed        = "dismissed"
	DecisionResolved         = "resolved" // the owner fixed it: the reports are upheld, nothing goes on the owner's record
	DecisionSourcesRequested = "sources-requested"
	DecisionRemoved          = "removed" // Case.RemoveScope says what was removed
	DecisionEscalated        = "escalated"
)

// What a Remove decision removed (Case.RemoveScope).
const (
	RemoveSection = "section" // the case's section
	RemoveArticle = "article" // the whole article: the article's other open cases close with ResolutionArticleRemoved
)

// How a case ended (Case.Resolution). Merged and article-removed close a case without a
// decision of its own; sources-added and removed-after-deadline follow a decision on a case
// whose sources were requested; overturned marks a decision a later one reversed.
const (
	ResolutionSourcesAdded         = "sources-added"          // Resolved after Request sources
	ResolutionRemovedAfterDeadline = "removed-after-deadline" // Remove after the sources deadline passed
	ResolutionMerged               = "merged"                 // Change part moved it onto an open case with the same key: Case.MergedIntoIssueID
	ResolutionArticleRemoved       = "article-removed"        // another case on the article removed the whole article
	ResolutionOverturned           = "overturned"             // the case's decision was reversed
)

// SectionWholeArticle and SectionIntro are the two Case.SectionAnchor values that aren't a
// heading's id: a report on the whole article, and a passage before the first heading. Generated
// heading ids are slugs, which never contain a colon; an id written with attribute syntax
// ({#:intro}) can be SectionIntro, so the report form's parts leave such a heading out.
const (
	SectionWholeArticle = ""
	SectionIntro        = ":intro"
)

// Who a case waits for (Case.WaitingOn).
const (
	WaitingOnOwner = "owner" // sources requested: the owner replies, or adds a source
	WaitingOnAdmin = "admin" // escalated: a site admin decides
)

// Why a case came back to its moderator (Case.Attention).
const (
	AttentionNeedsReply     = "needs_reply"     // the owner replied; the moderator answers
	AttentionSourceAdded    = "source_added"    // the owner added a source; the moderator decides if it's enough
	AttentionDeadlinePassed = "deadline_passed" // the sources deadline passed; nothing is removed automatically
	AttentionAdminDecided   = "admin_decided"   // the site admin decided an escalated case
)

// LabelName returns the name of the kind's label.
func (k CaseKind) LabelName() string {
	return "kind/" + string(k)
}

// Case is the moderation data of a case issue: all the reports for one reason on one part of
// one target (foundations decisions 13). An article can have several open cases, one per
// section and reason. Its fields are authoritative; the case issue's labels are projections of
// them (foundations decisions 1.2).
// MaxSectionLength is the length, in characters, of the section_anchor and section_title
// columns of moderation_case and moderation_submission (VARCHAR(255)).
const MaxSectionLength = 255

type Case struct {
	IssueID      int64    `xorm:"pk"`
	Kind         CaseKind `xorm:"VARCHAR(16) INDEX NOT NULL"`
	TargetRepoID int64    `xorm:"INDEX(target_part) NOT NULL DEFAULT 0"` // the composite index also serves lookups by article
	// SectionAnchor is the reported part: a heading's id, SectionIntro or SectionWholeArticle.
	// SectionTitle is that heading's text when the case was opened ("" for the other two).
	SectionAnchor   string `xorm:"VARCHAR(255) INDEX(target_part) NOT NULL DEFAULT ''"`
	SectionTitle    string `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Reason          Reason `xorm:"VARCHAR(32) INDEX(target_part) NOT NULL DEFAULT ''"`
	TargetSubjectID int64  `xorm:"INDEX NOT NULL DEFAULT 0"`
	TargetUserID    int64  `xorm:"INDEX NOT NULL DEFAULT 0"`
	FlagDetail      string `xorm:"VARCHAR(255)"` // Story 2
	FlaggedBlocks   string `xorm:"TEXT"`         // JSON, written by the Request sources action

	// Decision, Resolution and NeedsAdmin are mirrored by the decision/*, resolution/* and
	// status/needs-admin labels.
	Decision   string `xorm:"VARCHAR(32) INDEX NOT NULL DEFAULT ''"`
	Resolution string `xorm:"VARCHAR(32) INDEX NOT NULL DEFAULT ''"`
	NeedsAdmin bool   `xorm:"INDEX NOT NULL DEFAULT false"`
	// RemoveScope is RemoveSection or RemoveArticle when Decision is DecisionRemoved.
	RemoveScope string `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	// ReporterNote is what the decision tells the case's reporters; required for a dismissal.
	// One note per case: every report in it is for the same reason on the same part.
	ReporterNote string `xorm:"TEXT"`
	// MergedIntoIssueID is the case this one was merged into (ResolutionMerged).
	MergedIntoIssueID int64 `xorm:"NOT NULL DEFAULT 0"`

	AssignedUnix        timeutil.TimeStamp // the 48h timer start
	TakenUnix           timeutil.TimeStamp
	DecidedBy           int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	DecidedUnix         timeutil.TimeStamp `xorm:"INDEX"`
	ReopenedCount       int                `xorm:"NOT NULL DEFAULT 0"` // incremented by each reopen
	ReopenedUnix        timeutil.TimeStamp // set by each reopen; the case shows "Reopened", see IsReexamining
	PreviousCaseIssueID int64              `xorm:"NOT NULL DEFAULT 0"`

	// WaitingOn is who the case waits for (foundations decisions 12): the owner after Request
	// sources, a site admin after Escalate. The case keeps its moderator and counts toward
	// their limit, but the 48h return skips it while it waits.
	WaitingOn string `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT ''"`
	// Attention is why the case came back to its moderator (ReturnToModerator), shown on the
	// case until the moderator acts on it.
	Attention string `xorm:"VARCHAR(24) INDEX NOT NULL DEFAULT ''"`

	CreatedUnix timeutil.TimeStamp `xorm:"INDEX created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

// TableName keeps the table name explicit: the type is moderation.Case.
func (*Case) TableName() string { return "moderation_case" }

func init() {
	db.RegisterModel(new(Case))
	db.RegisterModel(new(Submission))
	db.RegisterModel(new(Report))
	db.RegisterModel(new(Audit))
}

// InsertCase records the moderation data of a new case issue.
func InsertCase(ctx context.Context, c *Case) error {
	return db.Insert(ctx, c)
}

// GetCase returns the case of a case issue, or nil if the issue isn't one.
func GetCase(ctx context.Context, issueID int64) (*Case, error) {
	c := new(Case)
	has, err := db.GetEngine(ctx).ID(issueID).Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// GetCasesByIssueIDs returns the cases of the case issues, by issue id. An id that isn't a case
// is left out.
func GetCasesByIssueIDs(ctx context.Context, issueIDs []int64) (map[int64]*Case, error) {
	cases := make(map[int64]*Case, len(issueIDs))
	if len(issueIDs) == 0 {
		return cases, nil
	}
	return cases, db.GetEngine(ctx).In("issue_id", issueIDs).Find(&cases)
}

// openCasesOfRepo selects the open cases of a repository target; the query joins issue. Only
// cases in the current cases repository count: after [moderation] REPO is changed and setup
// run again, the cases left in the old one are out of the workspace, so a new report opens a
// new case rather than joining one that moderators can no longer reach.
func openCasesOfRepo(repoID int64) builder.Cond {
	return builder.Eq{"moderation_case.target_repo_id": repoID, "issue.is_closed": false}.
		And(builder.In("issue.repo_id", repo_model.ModerationCasesRepoIDCond()))
}

// FindOpenCase returns the open case for a reason on a part of a repository target, or nil.
// Callers that may create one hold the target's global lock and call it inside their
// transaction.
func FindOpenCase(ctx context.Context, repoID int64, section string, reason Reason) (*Case, error) {
	c := new(Case)
	has, err := db.GetEngine(ctx).
		Join("INNER", "issue", "issue.id = moderation_case.issue_id").
		Where(openCasesOfRepo(repoID).And(builder.Eq{"moderation_case.section_anchor": section, "moderation_case.reason": reason})).
		Desc("moderation_case.issue_id").
		Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// FindOpenCasesByTargetRepo returns every open case of a repository target, oldest first: the
// case page's switcher, and the cases a whole-article removal closes.
func FindOpenCasesByTargetRepo(ctx context.Context, repoID int64) ([]*Case, error) {
	cases := make([]*Case, 0, 2)
	return cases, db.GetEngine(ctx).
		Join("INNER", "issue", "issue.id = moderation_case.issue_id").
		Where(openCasesOfRepo(repoID)).
		Asc("moderation_case.issue_id").Find(&cases)
}

// HasPriorRemoval reports whether another closed case on the repository (not exceptIssueID)
// removed a section or the whole article: the case page's "Removed before" marker. A removal
// that was overturned doesn't count.
func HasPriorRemoval(ctx context.Context, repoID, exceptIssueID int64) (bool, error) {
	return db.GetEngine(ctx).Table("moderation_case").
		Join("INNER", "issue", "issue.id = moderation_case.issue_id").
		Where(builder.Eq{
			"moderation_case.target_repo_id": repoID,
			"moderation_case.decision":       DecisionRemoved,
			"issue.is_closed":                true,
		}.And(builder.Neq{"moderation_case.resolution": ResolutionOverturned, "moderation_case.issue_id": exceptIssueID})).
		Exist()
}

// CountUpheldViolations counts the cases that upheld a violation by the user: closed cases
// about an article they own or about them, whose decision removed something, and that weren't
// overturned. The case page's owner line shows it. Resolved and dismissed cases put nothing on
// the record (foundations decisions 13); Story 3's record may count more.
func CountUpheldViolations(ctx context.Context, userID int64) (int64, error) {
	if userID <= 0 {
		return 0, nil
	}
	return db.GetEngine(ctx).Table("moderation_case").
		Join("INNER", "issue", "issue.id = moderation_case.issue_id").
		Where(builder.Eq{
			"moderation_case.decision": DecisionRemoved,
			"issue.is_closed":          true,
		}.And(builder.Neq{"moderation_case.resolution": ResolutionOverturned}).
			And(aboutUserCond(userID))).
		Count()
}

// CountEarlierCases counts the closed cases on a repository other than exceptIssueID, merged ones
// left out (their reports went on in another case): the case page's "Earlier cases" marker.
func CountEarlierCases(ctx context.Context, repoID, exceptIssueID int64) (int64, error) {
	return db.GetEngine(ctx).Table("moderation_case").
		Join("INNER", "issue", "issue.id = moderation_case.issue_id").
		Where(builder.Eq{"moderation_case.target_repo_id": repoID, "issue.is_closed": true}.
			And(builder.Neq{"moderation_case.resolution": ResolutionMerged, "moderation_case.issue_id": exceptIssueID})).
		Count()
}

// SetCasePart moves a case to another part of its target (Change part). The caller holds the
// target's lock and has checked that no other open case has the new key.
func SetCasePart(ctx context.Context, caseIssueID int64, section, title string) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("section_anchor", "section_title").
		Update(&Case{SectionAnchor: section, SectionTitle: title})
	return err
}

// MarkMerged records that a case was merged into another.
func MarkMerged(ctx context.Context, caseIssueID, intoIssueID int64) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("resolution", "merged_into_issue_id").
		Update(&Case{Resolution: ResolutionMerged, MergedIntoIssueID: intoIssueID})
	return err
}

// SetDecision records a moderator's decision on a case: what was decided, its scope (Remove
// only), the note to the reporters, who decided and when. It doesn't close the case. The time
// is now, but not before the last reopen, which MarkReopened can have put a second ahead.
// c is the case as read under its lock; its fields are updated too.
func SetDecision(ctx context.Context, c *Case, decision, scope, reporterNote string, by int64, now timeutil.TimeStamp) error {
	c.Decision, c.RemoveScope, c.ReporterNote, c.DecidedBy = decision, scope, reporterNote, by
	c.DecidedUnix = max(now, c.ReopenedUnix)
	_, err := db.GetEngine(ctx).ID(c.IssueID).Cols("decision", "remove_scope", "reporter_note", "decided_by", "decided_unix").Update(c)
	return err
}

// SetResolution records how the case ended (a Resolution* value).
func SetResolution(ctx context.Context, caseIssueID int64, resolution string) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("resolution").Update(&Case{Resolution: resolution})
	return err
}

// SetFlaggedBlocks records the passages Request sources flagged (MarshalFlaggedBlocks).
func SetFlaggedBlocks(ctx context.Context, caseIssueID int64, blocks string) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("flagged_blocks").Update(&Case{FlaggedBlocks: blocks})
	return err
}

// SetNeedsAdmin marks the case as escalated to a site admin, or clears it when the admin decides.
func SetNeedsAdmin(ctx context.Context, caseIssueID int64, needsAdmin bool) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("needs_admin").Update(&Case{NeedsAdmin: needsAdmin})
	return err
}

// MarkReopened records a reopen: reopened_count goes up by one, and reopened_unix is now, but
// at least a second after the last decision. IsReexamining compares whole seconds: a reopen in
// the decision's second would be missed. c is the case as read under its lock; its
// ReopenedUnix is updated too.
func MarkReopened(ctx context.Context, c *Case, now timeutil.TimeStamp) error {
	c.ReopenedUnix = max(now, c.DecidedUnix+1)
	_, err := db.GetEngine(ctx).ID(c.IssueID).Incr("reopened_count").Cols("reopened_unix").
		Update(&Case{ReopenedUnix: c.ReopenedUnix})
	return err
}

// IsReexamining reports whether the case was reopened after its last decision: the earlier
// verdicts stay in place, and reporters are shown that the case is being re-examined, until
// the new decision.
func (c *Case) IsReexamining() bool {
	return c.ReopenedUnix > c.DecidedUnix
}

// StartWaiting marks the case as waiting for the owner or a site admin. The 48h return skips
// it until ReturnToModerator. It clears Attention: the moderator has acted on it.
func StartWaiting(ctx context.Context, caseIssueID int64, on string) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("waiting_on", "attention").Update(&Case{WaitingOn: on})
	return err
}

// ReturnToModerator ends the wait and gives the case back to its moderator with why it came
// back. The 48h timer restarts at now. A case nobody holds stays in the Queue, where the
// deadline-passed priority puts it on top.
func ReturnToModerator(ctx context.Context, caseIssueID int64, attention string, now timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("waiting_on", "attention", "assigned_unix").
		Update(&Case{Attention: attention, AssignedUnix: now})
	return err
}

// KeepsAttentionAtDeadline reports whether the case came back because the owner did something:
// that tells its moderator more than the passed deadline, which the priority shows anyway.
func (c *Case) KeepsAttentionAtDeadline() bool {
	return c.Attention == AttentionSourceAdded || c.Attention == AttentionNeedsReply
}

// StopWaiting clears who the case waits for and its attention: a decision closed it.
func StopWaiting(ctx context.Context, caseIssueID int64) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("waiting_on", "attention").Update(&Case{})
	return err
}

// ClearAttention is called by the moderator's next action on the case.
func ClearAttention(ctx context.Context, caseIssueID int64) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("attention").Update(&Case{})
	return err
}

// StartAssignment records that the case was just taken or assigned: the assignment timer
// starts, and the queue shows when it was taken. The caller has just added the assignee.
func StartAssignment(ctx context.Context, caseIssueID int64, now timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("assigned_unix", "taken_unix").
		Update(&Case{AssignedUnix: now, TakenUnix: now})
	return err
}

// EndAssignment clears the assignment timer and the taken time: the case is back in the queue.
// Its WaitingOn and Attention are kept.
func EndAssignment(ctx context.Context, caseIssueID int64) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("assigned_unix", "taken_unix").Update(&Case{})
	return err
}

// RestartAssignmentTimer gives the case's moderator a new [moderation] ASSIGNMENT_TIMEOUT
// (queue-take decisions, 2026-12-12). Only actions that move the case forward in a way someone
// else can see restart it: a message to the owner or the reporters, and a decision that leaves
// the case open (Request sources, Escalate). Taking or being assigned a case starts the timer
// (StartAssignment), and ReturnToModerator restarts it itself. Viewing the case, internal
// notes, label, part or reason edits and other moderators' comments don't restart it, and
// there is no "extend" action.
//
// Escalate and Request sources call it (ApplyDecision). TODO: the messages to the owner and the
// reporters must too.
func RestartAssignmentTimer(ctx context.Context, caseIssueID int64, now timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).ID(caseIssueID).Cols("assigned_unix").Update(&Case{AssignedUnix: now})
	return err
}

// RemoveCaseAssignees removes every assignee of a case issue without a timeline comment: the
// return after ASSIGNMENT_TIMEOUT, which has no author to write one as. The returned_to_queue
// audit entry is the record.
func RemoveCaseAssignees(ctx context.Context, caseIssueID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"issue_id": caseIssueID}).
		Delete(new(issues_model.IssueAssignees))
	return err
}
