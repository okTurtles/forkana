// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/modules/container"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"

	"xorm.io/builder"
	"xorm.io/xorm"
)

// QueueState is the queue's Status filter.
type QueueState string

const (
	QueueOpen   QueueState = "open"   // cases still waiting for a decision
	QueueClosed QueueState = "closed" // decided, merged or closed with their article
	QueueAll    QueueState = "all"
)

// QueueSort is the queue's sort.
type QueueSort string

const (
	QueueSortPriority QueueSort = "priority" // the queue's order (orderOpen); closed cases newest first
	QueueSortOldest   QueueSort = "oldest"   // longest waiting first
	QueueSortDeadline QueueSort = "deadline" // nearest sources deadline first, cases without one last
)

// QueueAssignee filters the queue by assignee.
type QueueAssignee string

const (
	QueueAnyAssignee QueueAssignee = ""
	QueueAssignedMe  QueueAssignee = "me"   // the doer's cases: "Assigned to me", "View my cases"
	QueueUnassigned  QueueAssignee = "none" // nobody holds them
)

// MaxQueueSearchWords caps how many search words are matched.
const MaxQueueSearchWords = 10

// QueueOptions selects a page of the moderation queue. Every moderator sees every case:
// escalated ones too, which only site admins can act on, so sort after the others for anyone
// else (queue decisions, 2026-12-12).
type QueueOptions struct {
	DoerID      int64
	DoerIsAdmin bool
	Kind        CaseKind // "" for every kind
	State       QueueState
	Sort        QueueSort
	Assignee    QueueAssignee
	Words       []string // each must match the case's article, section, subject or owner
	Page        int      // 1-based
	PageSize    int
	// Takeable keeps only the cases Take next can give the doer: neither escalated (even for a
	// site admin, who uses Assign to me) nor the doer's own (ownCond).
	Takeable bool
}

// waitingSince is when a case started waiting: when it was opened, or when it was last
// reopened (queue decisions, 2026-12-12). It is the "Waiting" column and the "longest waiting"
// order. A closed case's reopen time is from before it closed; closed cases aren't sorted by it.
// Case.WaitingSince is the same rule in Go: change both together.
const waitingSince = "CASE WHEN moderation_case.reopened_unix > 0 THEN moderation_case.reopened_unix ELSE issue.created_unix END"

// WaitingSince is waitingSince in Go, for the Waiting column: when the case was opened (its
// issue's created time), or last reopened.
func (c *Case) WaitingSince(created timeutil.TimeStamp) timeutil.TimeStamp {
	if c.ReopenedUnix > 0 {
		return c.ReopenedUnix
	}
	return created
}

// queueBaseCond selects the case issues of the current cases repository; the query joins
// moderation_case, which only case issues have a row in.
func queueBaseCond() builder.Cond {
	return builder.Eq{"issue.is_pull": false}.
		And(builder.In("issue.repo_id", repo_model.ModerationCasesRepoIDCond()))
}

func queueSession(ctx context.Context) *xorm.Session {
	return db.GetEngine(ctx).Table("issue").
		Join("INNER", "moderation_case", "moderation_case.issue_id = issue.id")
}

// assignedTo selects the issues assigned to the user.
func assignedTo(userID int64) builder.Cond {
	return builder.In("issue.id", builder.Select("issue_id").From("issue_assignees").
		Where(builder.Eq{"assignee_id": userID}))
}

// unassigned selects the issues nobody is assigned to.
func unassigned() builder.Cond {
	return builder.NotIn("issue.id", builder.Select("issue_id").From("issue_assignees"))
}

// aboutUserCond selects the cases about the user: about an article they own, or about them.
func aboutUserCond(userID int64) builder.Cond {
	return builder.Or(
		builder.In("moderation_case.target_repo_id",
			builder.Select("repository.id").From("repository").Where(builder.Eq{"repository.owner_id": userID})),
		builder.Eq{"moderation_case.target_user_id": userID},
	)
}

// ownCond selects the doer's own cases, which they can't take (queue-take decisions,
// 2026-12-12): about an article they own, about them, or with a report of theirs. A site admin
// is held to the same rule. Subqueries, so a case is never listed twice.
func ownCond(doerID int64) builder.Cond {
	return builder.Or(
		aboutUserCond(doerID),
		builder.In("moderation_case.issue_id",
			builder.Select("moderation_report.case_issue_id").From("moderation_report").
				Where(builder.Eq{"moderation_report.reporter_id": doerID})),
	)
}

// OwnCaseIssueIDs returns which of the case issues are the doer's own (ownCond), in one query.
func OwnCaseIssueIDs(ctx context.Context, doerID int64, caseIssueIDs []int64) (container.Set[int64], error) {
	own := make(container.Set[int64])
	if doerID <= 0 || len(caseIssueIDs) == 0 {
		return own, nil
	}
	var ids []int64
	if err := db.GetEngine(ctx).Table("moderation_case").Cols("moderation_case.issue_id").
		Where(builder.In("moderation_case.issue_id", caseIssueIDs).And(ownCond(doerID))).
		Find(&ids); err != nil {
		return nil, fmt.Errorf("find own cases: %w", err)
	}
	own.AddMultiple(ids...)
	return own, nil
}

// searchCond matches each word against the case's section title, and its article, the
// article's subject and owner (and, for the case kinds of later stories, its target user and
// subject). Subqueries rather than joins, so a case is never listed twice. Reporters'
// explanations aren't searched (queue decisions, 2026-12-12).
func searchCond(words []string) builder.Cond {
	cond := builder.NewCond()
	for i, w := range words {
		if i == MaxQueueSearchWords {
			break
		}
		users := builder.Select("`user`.id").From("`user`").
			Where(db.BuildCaseInsensitiveLike("`user`.lower_name", w))
		subjects := builder.Select("subject.id").From("subject").
			Where(db.BuildCaseInsensitiveLike("subject.name", w))
		repos := builder.Select("repository.id").From("repository").Where(builder.Or(
			db.BuildCaseInsensitiveLike("repository.lower_name", w),
			builder.In("repository.subject_id", subjects),
			builder.In("repository.owner_id", users),
		))
		cond = cond.And(builder.Or(
			db.BuildCaseInsensitiveLike("moderation_case.section_title", w),
			builder.In("moderation_case.target_repo_id", repos),
			builder.In("moderation_case.target_user_id", users),
			builder.In("moderation_case.target_subject_id", subjects),
		))
	}
	return cond
}

// listCond is the condition of the list and of the tabs: the tabs ignore the kind.
func (opts *QueueOptions) listCond(withKind bool) builder.Cond {
	cond := queueBaseCond()
	switch opts.State {
	case QueueClosed:
		cond = cond.And(builder.Eq{"issue.is_closed": true})
	case QueueAll:
	default:
		cond = cond.And(builder.Eq{"issue.is_closed": false})
	}
	if withKind && opts.Kind != "" {
		cond = cond.And(builder.Eq{"moderation_case.kind": opts.Kind})
	}
	switch opts.Assignee {
	case QueueAssignedMe:
		cond = cond.And(assignedTo(opts.DoerID))
	case QueueUnassigned:
		cond = cond.And(unassigned())
	}
	if len(opts.Words) > 0 {
		cond = cond.And(searchCond(opts.Words))
	}
	if opts.Takeable {
		cond = cond.And(builder.Eq{"moderation_case.needs_admin": false})
		if opts.DoerID > 0 { // ownCond(0) would match every case without a target user
			cond = cond.And(builder.Not{ownCond(opts.DoerID)})
		}
	}
	return cond
}

// orderOpen orders open cases. By priority: child safety, then deadline passed, then
// the doer's own cases, then High, then the longest waiting.
func (opts *QueueOptions) orderOpen(sess *xorm.Session) {
	if !opts.DoerIsAdmin {
		sess.OrderBy("moderation_case.needs_admin ASC") // escalated: only a site admin can act on it
	}
	switch opts.Sort {
	case QueueSortOldest:
		sess.OrderBy(waitingSince + " ASC")
		return
	case QueueSortDeadline:
		sess.OrderBy("CASE WHEN issue.deadline_unix = 0 THEN 1 ELSE 0 END ASC").OrderBy("issue.deadline_unix ASC")
	}
	sess.OrderBy("CASE WHEN issue.priority >= 2 THEN issue.priority ELSE 0 END DESC").
		OrderBy("CASE WHEN EXISTS (SELECT 1 FROM issue_assignees WHERE issue_assignees.issue_id = issue.id AND issue_assignees.assignee_id = ?) THEN 1 ELSE 0 END DESC", opts.DoerID).
		OrderBy("issue.priority DESC").
		OrderBy(waitingSince + " ASC")
}

// orderClosed orders closed cases: the most recently closed first, or the oldest first. The
// closing time, not decided_unix: a merged case, or one closed with its article, has no
// decision of its own.
func (opts *QueueOptions) orderClosed(sess *xorm.Session) {
	if opts.Sort == QueueSortOldest {
		sess.OrderBy("CASE WHEN issue.is_closed = ? THEN issue.created_unix ELSE 0 END ASC", true)
		return
	}
	sess.OrderBy("issue.closed_unix DESC")
}

func (opts *QueueOptions) order(sess *xorm.Session) {
	switch opts.State {
	case QueueClosed:
		opts.orderClosed(sess)
	case QueueAll:
		// Open cases first (false sorts first on every database), then each part in its own
		// view's order. Open cases tie in orderClosed: their closed_unix is 0, reopening
		// clears it.
		sess.OrderBy("issue.is_closed ASC")
		opts.orderClosed(sess)
		opts.orderOpen(sess)
	default:
		opts.orderOpen(sess)
	}
	sess.OrderBy("issue.id ASC") // stable pages
}

// FindQueueCases returns a page of the queue's case issues, in order, and how many cases match.
func FindQueueCases(ctx context.Context, opts *QueueOptions) ([]*issues_model.Issue, int64, error) {
	cond := opts.listCond(true)
	total, err := queueSession(ctx).Where(cond).Count()
	if err != nil {
		return nil, 0, fmt.Errorf("count queue cases: %w", err)
	}
	pageSize := max(opts.PageSize, 1)
	page := max(opts.Page, 1)
	// Compared in pages, not rows: (page-1)*pageSize overflows for a huge ?page=.
	lastPage := (total + int64(pageSize) - 1) / int64(pageSize)
	if total == 0 || int64(page) > lastPage {
		return nil, total, nil
	}
	sess := queueSession(ctx).Select("`issue`.*").Where(cond)
	opts.order(sess)
	issues := make([]*issues_model.Issue, 0, pageSize)
	if err := sess.Limit(pageSize, (page-1)*pageSize).Find(&issues); err != nil {
		return nil, 0, fmt.Errorf("find queue cases: %w", err)
	}
	return issues, total, nil
}

// CountQueueTabs counts the cases of each kind under the list's filters, its kind left out:
// the queue's All, Articles, Forks and Users tabs.
func CountQueueTabs(ctx context.Context, opts *QueueOptions) (map[CaseKind]int64, error) {
	var rows []struct {
		Kind CaseKind
		N    int64
	}
	if err := queueSession(ctx).Select("moderation_case.kind AS kind, COUNT(*) AS n").
		Where(opts.listCond(false)).GroupBy("moderation_case.kind").Find(&rows); err != nil {
		return nil, fmt.Errorf("count queue tabs: %w", err)
	}
	counts := make(map[CaseKind]int64, len(rows))
	for _, r := range rows {
		counts[r.Kind] = r.N
	}
	return counts, nil
}

// QueueCounts is the moderator's workload, over every open case whatever the queue's filters.
type QueueCounts struct {
	Open              int64 `xorm:"n_open"`
	Mine              int64 `xorm:"n_mine"`
	MineOver24h       int64 `xorm:"n_mine_over"`
	Unassigned        int64 `xorm:"n_unassigned"` // escalated cases left out: they wait for an admin
	UnassignedOver24h int64 `xorm:"n_unassigned_over"`
	DueIn7Days        int64 `xorm:"n_due"`     // sources deadlines in the next 7 days
	Overdue           int64 `xorm:"n_overdue"` // sources deadlines already passed
}

// CountQueueSummary counts the doer's workload in one query.
func CountQueueSummary(ctx context.Context, doerID int64, now timeutil.TimeStamp) (*QueueCounts, error) {
	// Every value written into the SELECT is an int64 from the caller, never user text: the
	// select list takes no bound arguments.
	mine := fmt.Sprintf("EXISTS (SELECT 1 FROM issue_assignees WHERE issue_assignees.issue_id = issue.id AND issue_assignees.assignee_id = %d)", doerID)
	nobody := "NOT EXISTS (SELECT 1 FROM issue_assignees WHERE issue_assignees.issue_id = issue.id)"
	free := fmt.Sprintf("%s AND moderation_case.needs_admin = %s", nobody, sqlFalse())
	over := fmt.Sprintf("%s <= %d", waitingSince, int64(now)-24*60*60)
	sources := fmt.Sprintf("moderation_case.decision = '%s' AND issue.deadline_unix > 0", DecisionSourcesRequested)
	due := fmt.Sprintf("%s AND issue.deadline_unix > %d AND issue.deadline_unix <= %d", sources, int64(now), int64(now)+7*24*60*60)
	overdue := fmt.Sprintf("%s AND issue.deadline_unix <= %d", sources, int64(now))
	sum := func(cond, alias string) string {
		return fmt.Sprintf("COALESCE(SUM(CASE WHEN %s THEN 1 ELSE 0 END), 0) AS %s", cond, alias)
	}
	counts := new(QueueCounts)
	_, err := queueSession(ctx).Select("COUNT(*) AS n_open, " +
		sum(mine, "n_mine") + ", " +
		sum(mine+" AND "+over, "n_mine_over") + ", " +
		sum(free, "n_unassigned") + ", " +
		sum(free+" AND "+over, "n_unassigned_over") + ", " +
		sum(due, "n_due") + ", " +
		sum(overdue, "n_overdue")).
		Where(queueBaseCond().And(builder.Eq{"issue.is_closed": false})).
		Get(counts)
	if err != nil {
		return nil, fmt.Errorf("count queue summary: %w", err)
	}
	return counts, nil
}

// notWaitingCond selects the cases that wait for nobody: their assignment timer runs. It is
// services/moderation's isWaiting in SQL: change both together.
func notWaitingCond() builder.Cond {
	return builder.Eq{"moderation_case.waiting_on": "", "moderation_case.needs_admin": false}
}

// staleCond selects the open, assigned cases that wait for nobody and whose assignment timer
// started at or before `before`: the cases the return gives back to the queue. It mirrors the
// queue's ReturnsAtUnix. Cases assigned before the timer existed (assigned_unix = 0) are left
// alone. Taking a case again restarts its timer, so a case re-taken since it was selected no
// longer matches.
func staleCond(before timeutil.TimeStamp) builder.Cond {
	return queueBaseCond().And(
		builder.Eq{"issue.is_closed": false},
		builder.In("issue.id", builder.Select("issue_id").From("issue_assignees")),
		notWaitingCond(),
		builder.Gt{"moderation_case.assigned_unix": 0},
		builder.Lte{"moderation_case.assigned_unix": before},
	)
}

// FindStaleCaseIDs returns up to limit stale cases (staleCond), oldest timer first, by issue id.
// A subquery rather than a join to issue_assignees, so a case is listed once whatever its
// assignees.
func FindStaleCaseIDs(ctx context.Context, before timeutil.TimeStamp, limit int) ([]int64, error) {
	ids := make([]int64, 0, limit)
	err := queueSession(ctx).Select("issue.id").Where(staleCond(before)).
		OrderBy("moderation_case.assigned_unix ASC").OrderBy("issue.id ASC").
		Limit(limit).Find(&ids)
	if err != nil {
		return nil, fmt.Errorf("find stale cases: %w", err)
	}
	return ids, nil
}

// IsStaleCase reports whether the case is still stale (staleCond). The return checks it again
// under the case's lock.
func IsStaleCase(ctx context.Context, caseIssueID int64, before timeutil.TimeStamp) (bool, error) {
	return queueSession(ctx).Where(staleCond(before).And(builder.Eq{"issue.id": caseIssueID})).Exist()
}

// FindDeadlinePassedCaseIDs returns up to limit open Request sources cases whose deadline is
// past and that the deadline check still has to handle, oldest deadline first: those not yet
// returned to their moderator for it, and those whose priority is still below minPriority.
//
// The returned_to_moderator audit entry since the decision is what marks a case as returned: its
// priority can already be as high for another reason (child safety, or a report filed after the
// deadline), and its attention is cleared by the moderator's next action. A case that came back
// because the owner did something keeps that attention (KeepsAttentionAtDeadline).
func FindDeadlinePassedCaseIDs(ctx context.Context, now timeutil.TimeStamp, minPriority, limit int) ([]int64, error) {
	notReturned := builder.NotIn("moderation_case.attention", AttentionSourceAdded, AttentionNeedsReply).
		And(builder.Expr("NOT EXISTS (SELECT 1 FROM moderation_audit WHERE moderation_audit.case_issue_id = issue.id"+
			" AND moderation_audit.action = ? AND moderation_audit.summary = ? AND moderation_audit.created_unix >= moderation_case.decided_unix)",
			AuditReturnedToModerator, AttentionDeadlinePassed))
	ids := make([]int64, 0, limit)
	err := queueSession(ctx).Select("issue.id").
		Where(queueBaseCond().And(
			builder.Eq{
				"issue.is_closed":             false,
				"moderation_case.decision":    DecisionSourcesRequested,
				"moderation_case.needs_admin": false,
			},
			builder.Gt{"issue.deadline_unix": 0},
			builder.Lte{"issue.deadline_unix": now},
			builder.Or(notReturned, builder.Lt{"issue.priority": minPriority}),
		)).
		OrderBy("issue.deadline_unix ASC").OrderBy("issue.id ASC").
		Limit(limit).Find(&ids)
	if err != nil {
		return nil, fmt.Errorf("find cases past their deadline: %w", err)
	}
	return ids, nil
}

// sqlFalse is the database's literal for a false boolean column.
func sqlFalse() string {
	if setting.Database.Type.IsPostgreSQL() {
		return "false"
	}
	return "0"
}
