// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"strings"
	"time"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/container"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
)

// Why a case is High, for the queue's tooltip (QueueRow.HighWhy).
const (
	HighChildSafety    = "child_safety"
	HighDeadlinePassed = "deadline_passed"
	HighHarmful        = "harmful"
	HighReports        = "reports" // three or more submissions
)

// What the queue shows under a case's section (QueueRow.Status): why it came back to its
// moderator (the Case.Attention values), or what it waits for.
const (
	StatusDeadlinePassed = moderation_model.AttentionDeadlinePassed
	StatusReopened       = "reopened"
	StatusWaitingOwner   = "waiting_owner"
	StatusWaitingAdmin   = "waiting_admin"
)

// QueueOptions is what the queue page asks for. Values outside the known ones mean the default.
type QueueOptions struct {
	Kind     moderation_model.CaseKind // "" for All
	State    moderation_model.QueueState
	Sort     moderation_model.QueueSort
	Assignee moderation_model.QueueAssignee
	Group    bool   // group the page's rows by article
	Keywords string // matched against the article, section, subject and owner
	Page     int
}

// QueueSummary is the moderator's workload (the greeting and the three cards). It ignores the
// tab, the Status filter and the search.
type QueueSummary struct {
	moderation_model.QueueCounts
	Limit            int // [moderation] MAX_ASSIGNED_CASES
	RoomLeft         int // cases the doer can still take
	ReturnAfterHours int // [moderation] ASSIGNMENT_TIMEOUT in hours, for the copy
}

// QueueTabs counts the cases of each tab under the current filters.
type QueueTabs struct {
	All, Articles, Forks, Users int64
}

// QueueArticle is the article a case is about.
type QueueArticle struct {
	Repo    *repo_model.Repository
	Subject string           // the subject's title
	Owner   *user_model.User // the ghost user when the owner was deleted
	Link    string
}

// QueuePart is the part of the article a case is about. The page writes "Introduction" and
// "The whole article" itself.
type QueuePart struct {
	SectionAnchor string
	SectionTitle  string
	IsIntro       bool
	IsWhole       bool
}

// QueueRow is one case of the queue.
type QueueRow struct {
	Index       int64
	Link        string
	Kind        moderation_model.CaseKind
	Article     *QueueArticle // nil for a case that isn't about an article
	Part        QueuePart
	Reason      moderation_model.Reason
	ReasonGroup moderation_model.ReasonGroup
	Reporters   int64 // distinct reporters, reports on hold left out
	// FlaggedByForkana is always false in Story 1: Story 2 adds the record of where a case
	// came from, and fills it from there (queue decisions, 2026-12-12).
	FlaggedByForkana bool
	High             bool
	HighWhy          string // a High* value when High
	WaitingSinceUnix timeutil.TimeStamp
	Assignee         *user_model.User // nil when unassigned
	IsMine           bool
	TakenUnix        timeutil.TimeStamp // when the assignee took it
	Status           string             // a Status* or Attention* value, or ""
	// CanAct is false on an escalated case for a moderator who isn't a site admin (only an
	// admin can act on it), and on the doer's own cases: about their article or them, or
	// reported by them. Another moderator takes those.
	CanAct bool
	// NeedsAdmin: the case is escalated, and only a site admin can hold it.
	NeedsAdmin bool
	// ReturnsAtUnix is when an assigned case goes back to the queue; 0 when unassigned, or
	// while it waits for the owner or an admin.
	ReturnsAtUnix timeutil.TimeStamp
	IsClosed      bool
	Decision      string           // closed cases
	DecidedBy     *user_model.User // closed cases with a decision; the ghost user when the moderator was deleted
	DecidedUnix   timeutil.TimeStamp
	ClosedUnix    timeutil.TimeStamp
}

// QueueGroup is the page's rows about one article (QueueOptions.Group).
type QueueGroup struct {
	Article *QueueArticle
	Rows    []*QueueRow
}

// QueueView is the queue page's data.
type QueueView struct {
	Summary  QueueSummary
	Tabs     QueueTabs
	Rows     []*QueueRow
	Groups   []*QueueGroup // when grouped by article
	Total    int64         // cases matching the filters, every page
	Page     int
	PageSize int
	// AllClear and NoMatch are only set when the page has no rows: AllClear when nothing is
	// open at all, NoMatch when cases are open but the filters match none. A page past the
	// last one sets neither: Total says there are cases, and the pager leads back to them.
	AllClear bool
	NoMatch  bool
}

// Queue builds the moderation queue for a moderator. It runs the same number of queries
// whatever the page's size: the counts, the page, and one batched load for each kind of record
// the rows show. The one cost that grows is the article links': one query per distinct owner
// of the page's subject-bound articles, for their article indexes (through ctx's cache, so a
// request pays it once per owner).
func Queue(ctx context.Context, doer *user_model.User, opts QueueOptions) (*QueueView, error) {
	now := timeutil.TimeStampNow()
	mopts := &moderation_model.QueueOptions{
		DoerID:      doer.ID,
		DoerIsAdmin: doer.IsAdmin,
		Kind:        opts.Kind,
		State:       opts.State,
		Sort:        opts.Sort,
		Assignee:    opts.Assignee,
		Words:       strings.Fields(opts.Keywords),
		Page:        max(opts.Page, 1),
		PageSize:    max(setting.UI.IssuePagingNum, 1),
	}
	view := &QueueView{Page: mopts.Page, PageSize: mopts.PageSize}

	counts, err := moderation_model.CountQueueSummary(ctx, doer.ID, now)
	if err != nil {
		return nil, err
	}
	limit := setting.Moderation.MaxAssignedCases
	view.Summary = QueueSummary{
		QueueCounts:      *counts,
		Limit:            limit,
		RoomLeft:         max(limit-int(counts.Mine), 0),
		ReturnAfterHours: ReturnAfterHours(),
	}

	tabs, err := moderation_model.CountQueueTabs(ctx, mopts)
	if err != nil {
		return nil, err
	}
	for _, n := range tabs {
		view.Tabs.All += n
	}
	view.Tabs.Articles = tabs[moderation_model.CaseKindArticle]
	view.Tabs.Forks = tabs[moderation_model.CaseKindFork]
	view.Tabs.Users = tabs[moderation_model.CaseKindUser]

	issues, total, err := moderation_model.FindQueueCases(ctx, mopts)
	if err != nil {
		return nil, err
	}
	view.Total = total
	if len(issues) == 0 {
		view.AllClear = counts.Open == 0
		view.NoMatch = !view.AllClear && total == 0
		return view, nil
	}
	if view.Rows, err = queueRows(ctx, doer, issues); err != nil {
		return nil, err
	}
	if opts.Group {
		view.Groups = groupByArticle(view.Rows)
	}
	return view, nil
}

// queueRows builds the rows of a page of case issues, in their order.
func queueRows(ctx context.Context, doer *user_model.User, issues issues_model.IssueList) ([]*QueueRow, error) {
	ids := make([]int64, len(issues))
	for i, issue := range issues {
		ids[i] = issue.ID
	}
	cases, err := moderation_model.GetCasesByIssueIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load cases: %w", err)
	}
	if err := issues.LoadAssignees(ctx); err != nil {
		return nil, fmt.Errorf("load assignees: %w", err)
	}
	reporters, err := moderation_model.CountCaseReporters(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("count reporters: %w", err)
	}
	articles, err := loadQueueArticles(ctx, cases)
	if err != nil {
		return nil, err
	}
	own, err := moderation_model.OwnCaseIssueIDs(ctx, doer.ID, ids)
	if err != nil {
		return nil, err
	}
	deciders := make(container.Set[int64])
	for _, c := range cases {
		if c.DecidedBy > 0 {
			deciders.Add(c.DecidedBy)
		}
	}
	decidedBy := map[int64]*user_model.User{}
	if len(deciders) > 0 {
		if decidedBy, err = user_model.GetUsersMapByIDs(ctx, deciders.Values()); err != nil {
			return nil, fmt.Errorf("load deciding moderators: %w", err)
		}
	}

	rows := make([]*QueueRow, 0, len(issues))
	for _, issue := range issues {
		c := cases[issue.ID]
		if c == nil {
			// can't happen: the query joins moderation_case. Logged, so a broken join shows
			// instead of quietly shortening the page.
			log.Error("Queue: case issue %d has no moderation_case row", issue.ID)
			continue
		}
		row := &QueueRow{
			Index:   issue.Index,
			Link:    CaseLink(issue.Index),
			Kind:    c.Kind,
			Article: articles[c.TargetRepoID],
			Part: QueuePart{
				SectionAnchor: c.SectionAnchor,
				SectionTitle:  c.SectionTitle,
				IsIntro:       c.SectionAnchor == moderation_model.SectionIntro,
				IsWhole:       c.SectionAnchor == moderation_model.SectionWholeArticle,
			},
			Reason:           c.Reason,
			ReasonGroup:      c.Reason.Group(),
			Reporters:        reporters[issue.ID],
			High:             issue.Priority >= PriorityHigh,
			HighWhy:          highWhy(issue.Priority, c.Reason),
			Status:           queueStatus(issue, c),
			CanAct:           (!c.NeedsAdmin || doer.IsAdmin) && !own.Contains(issue.ID),
			NeedsAdmin:       c.NeedsAdmin,
			IsClosed:         issue.IsClosed,
			Decision:         c.Decision,
			DecidedBy:        decider(decidedBy, c.DecidedBy),
			DecidedUnix:      c.DecidedUnix,
			ClosedUnix:       issue.ClosedUnix,
			TakenUnix:        c.TakenUnix,
			WaitingSinceUnix: c.WaitingSince(issue.CreatedUnix),
		}
		if len(issue.Assignees) > 0 {
			row.Assignee = issue.Assignees[0]
			row.IsMine = row.Assignee.ID == doer.ID
			if !issue.IsClosed && c.AssignedUnix > 0 && !isWaiting(c) {
				row.ReturnsAtUnix = c.AssignedUnix.AddDuration(setting.Moderation.AssignmentTimeout)
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// CaseLink is the case page of the case issue with this index in the cases repository.
func CaseLink(index int64) string {
	return fmt.Sprintf("%s/-/moderation/cases/%d", setting.AppSubURL, index)
}

// loadQueueArticles loads the articles of the cases, with their owners and subjects, by id.
func loadQueueArticles(ctx context.Context, cases map[int64]*moderation_model.Case) (map[int64]*QueueArticle, error) {
	repoIDs := make(container.Set[int64])
	for _, c := range cases {
		if c.TargetRepoID > 0 {
			repoIDs.Add(c.TargetRepoID)
		}
	}
	articles := make(map[int64]*QueueArticle, len(repoIDs))
	if len(repoIDs) == 0 {
		return articles, nil
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, repoIDs.Values())
	if err != nil {
		return nil, fmt.Errorf("load articles: %w", err)
	}
	list := make(repo_model.RepositoryList, 0, len(repos))
	for _, repo := range repos {
		list = append(list, repo)
	}
	if err := list.LoadOwners(ctx); err != nil {
		return nil, fmt.Errorf("load article owners: %w", err)
	}
	if err := list.LoadSubjects(ctx); err != nil {
		return nil, fmt.Errorf("load article subjects: %w", err)
	}
	for _, repo := range list {
		owner := repo.Owner
		if owner == nil { // LoadOwners leaves a deleted owner nil
			owner = user_model.NewGhostUser()
		}
		a := &QueueArticle{Repo: repo, Owner: owner, Link: repo.LinkCtx(ctx)}
		if repo.SubjectRelation != nil {
			a.Subject = repo.SubjectRelation.Name
		}
		articles[repo.ID] = a
	}
	return articles, nil
}

// decider returns the moderator who decided the case: nil without a decision, the ghost user
// when they were deleted.
func decider(users map[int64]*user_model.User, id int64) *user_model.User {
	if id <= 0 {
		return nil
	}
	if u := users[id]; u != nil {
		return u
	}
	return user_model.NewGhostUser()
}

// highWhy says why a case is High: the priority, then its reason.
func highWhy(priority int, reason moderation_model.Reason) string {
	switch {
	case priority >= PriorityChildSafety:
		return HighChildSafety
	case priority == PriorityDeadlinePassed:
		return HighDeadlinePassed
	case priority < PriorityHigh:
		return ""
	case reason.Group() == moderation_model.ReasonGroupHarmful:
		return HighHarmful
	}
	return HighReports
}

// isWaiting reports whether the case waits for the owner or a site admin: its 48-hour return
// is paused, and the queue says what it waits for. An escalated case waits for an admin even
// when WaitingOn wasn't set with NeedsAdmin. models/moderation's notWaitingCond is the same rule
// in SQL, for the return after ASSIGNMENT_TIMEOUT: change both together.
func isWaiting(c *moderation_model.Case) bool {
	return c.NeedsAdmin || c.WaitingOn != ""
}

// ReturnAfterHours is how many hours an assigned case stays with its moderator before it goes
// back to the queue ([moderation] ASSIGNMENT_TIMEOUT), at least 1: the page says "after N hours".
func ReturnAfterHours() int {
	return max(1, int(setting.Moderation.AssignmentTimeout/time.Hour))
}

// queueStatus is what the queue shows under an open case's section: why it came back to its
// moderator, a passed deadline the cron hasn't returned yet, a reopen, or what it waits for.
func queueStatus(issue *issues_model.Issue, c *moderation_model.Case) string {
	switch {
	case issue.IsClosed:
		return ""
	case c.Attention != "":
		return c.Attention
	case issue.Priority == PriorityDeadlinePassed:
		return StatusDeadlinePassed
	case c.IsReexamining():
		return StatusReopened
	case c.NeedsAdmin || c.WaitingOn == moderation_model.WaitingOnAdmin:
		return StatusWaitingAdmin
	case c.WaitingOn == moderation_model.WaitingOnOwner:
		return StatusWaitingOwner
	}
	return ""
}

// groupByArticle buckets the rows by article, in the order each article first appears.
// Cases that aren't about an article are a group each.
func groupByArticle(rows []*QueueRow) []*QueueGroup {
	groups := make([]*QueueGroup, 0, len(rows))
	byRepo := make(map[int64]*QueueGroup, len(rows))
	for _, row := range rows {
		if row.Article == nil {
			groups = append(groups, &QueueGroup{Rows: []*QueueRow{row}})
			continue
		}
		g := byRepo[row.Article.Repo.ID]
		if g == nil {
			g = &QueueGroup{Article: row.Article}
			byRepo[row.Article.Repo.ID] = g
			groups = append(groups, g)
		}
		g.Rows = append(g.Rows, row)
	}
	return groups
}
