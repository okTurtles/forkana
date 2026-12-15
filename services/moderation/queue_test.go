// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/cache"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	"code.gitea.io/gitea/modules/timeutil"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/xorm/contexts"
)

const hour = int64(60 * 60)

// queueCase describes one case of the queue fixture. Times are relative to now, in hours ago
// (deadlines in hours from now).
type queueCase struct {
	name       string
	kind       moderation_model.CaseKind
	repo       int64 // the article; 0 for a user case
	section    string
	title      string
	reason     moderation_model.Reason
	priority   int
	created    int64 // hours ago
	assignee   int64
	assigned   int64 // hours ago, the 48h timer start
	needsAdmin bool
	waitingOn  string
	attention  string
	decision   string
	deadline   int64 // hours from now; 0 for none
	// minutes ago; 0 for never. Minutes rather than hours: a case reopened just now waits
	// less than every case opened hours ago.
	reopenedMinutes int64
	closed          int64 // hours ago; 0 for open
	decidedBy       int64
	reporters       []int64
}

// queueReportID numbers the fixture's reports, which are only rows, with no reason issue of
// their own. Shared by every createQueueCases call, so their ids never collide.
var queueReportID = func() *atomic.Int64 {
	var n atomic.Int64
	n.Store(1_000_000)
	return &n
}()

// queueSearchWord is only in a report's explanation: search must not find it.
const queueSearchWord = "zanzibarquokka"

// queryCounter counts every query run while it is active, whatever its context: a query run
// with context.Background() counts too. xorm can't remove a hook, so it stays on the shared test
// engine; the active flag keeps it from counting other tests' queries.
type queryCounter struct {
	active atomic.Bool
	n      atomic.Int64
}

func (q *queryCounter) BeforeProcess(c *contexts.ContextHook) (context.Context, error) {
	if q.active.Load() {
		q.n.Add(1)
	}
	return c.Ctx, nil
}

func (q *queryCounter) AfterProcess(*contexts.ContextHook) error { return nil }

func TestQueue(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	// Names of its own: the setup leaves the cases repository on disk, where TestEnsureSetup
	// would find it.
	defer test.MockVariableValue(&setting.Moderation.Org, "queue-moderation")()
	defer test.MockVariableValue(&setting.Moderation.Repo, "queue-cases")()
	defer test.MockVariableValue(&setting.Moderation.Team, "moderators")()
	defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 10)()
	defer test.MockVariableValue(&setting.UI.IssuePagingNum, 10)()
	ctx := t.Context()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	moderator := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.True(t, admin.IsAdmin)
	require.False(t, moderator.IsAdmin)
	_, err := EnsureSetup(ctx, SetupOptions{Owner: admin})
	require.NoError(t, err)
	casesRepo, err := GetCasesRepo(ctx)
	require.NoError(t, err)

	queue := func(t *testing.T, doer *user_model.User, opts QueueOptions) *QueueView {
		t.Helper()
		view, err := Queue(ctx, doer, opts)
		require.NoError(t, err)
		return view
	}

	t.Run("AllClearWithNothing", func(t *testing.T) {
		view := queue(t, moderator, QueueOptions{})
		assert.True(t, view.AllClear)
		assert.False(t, view.NoMatch)
		assert.Empty(t, view.Rows)
		assert.Zero(t, view.Summary.Open)
		assert.Equal(t, 10, view.Summary.RoomLeft)
		assert.Equal(t, 48, view.Summary.ReturnAfterHours)
	})

	// The second article gets a subject, so search can find a case by it; the third one too, so
	// its link reads its owner's article indexes (QueryCount).
	_, err = db.Exec(ctx, "UPDATE repository SET subject_id = ? WHERE id = ?", 2, 2)
	require.NoError(t, err)
	_, err = db.Exec(ctx, "UPDATE repository SET subject_id = ? WHERE id = ?", 1, 3)
	require.NoError(t, err)

	const m, o, a = int64(4), int64(5), int64(1) // the moderator, another moderator, the admin
	cs := moderation_model.ReasonChildSafety
	specs := []queueCase{
		{name: "cs1", reason: cs, priority: PriorityChildSafety, created: 2},
		{name: "cs2", reason: cs, priority: PriorityChildSafety, created: 10, assignee: o},
		{name: "dl1", reason: moderation_model.ReasonNoSource, priority: PriorityDeadlinePassed, created: 50, assignee: m, decision: moderation_model.DecisionSourcesRequested, deadline: -24},
		{name: "mine1", reason: moderation_model.ReasonNoSource, created: 5, assignee: m, assigned: 5, section: "early-life", title: "Early life"},
		{name: "mine2", reason: moderation_model.ReasonDoxxing, priority: PriorityHigh, created: 1, assignee: m},
		{name: "high1", reason: moderation_model.ReasonHateOrHarassment, priority: PriorityHigh, created: 30},
		{name: "high2", reason: moderation_model.ReasonNoSource, priority: PriorityHigh, created: 3, reporters: []int64{4, 5, 1, 4}},
		{name: "norm1", reason: moderation_model.ReasonOffTopicOrSpam, created: 40},
		{name: "norm2", reason: moderation_model.ReasonPlagiarism, created: 20, assignee: o},
		{name: "reop", reason: moderation_model.ReasonSomethingElse, created: 100, reopenedMinutes: 30},
		{name: "esc", reason: moderation_model.ReasonDoxxing, priority: PriorityHigh, created: 60, assignee: o, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, decision: moderation_model.DecisionEscalated},
		{name: "due1", reason: moderation_model.ReasonNoSource, created: 70, assignee: m, assigned: 70, decision: moderation_model.DecisionSourcesRequested, deadline: 72, waitingOn: moderation_model.WaitingOnOwner},
		{name: "due2", reason: moderation_model.ReasonNoSource, created: 80, assignee: o, decision: moderation_model.DecisionSourcesRequested, deadline: 240, waitingOn: moderation_model.WaitingOnOwner},
		{name: "attn", reason: moderation_model.ReasonNoSource, created: 90, assignee: m, attention: moderation_model.AttentionNeedsReply},
		{name: "fork1", kind: moderation_model.CaseKindFork, repo: 2, reason: moderation_model.ReasonOffTopicOrSpam, created: 15},
		{name: "user1", kind: moderation_model.CaseKindUser, reason: moderation_model.ReasonHateOrHarassment, created: 12},
		{name: "cl1", repo: 3, reason: moderation_model.ReasonNoSource, created: 300, closed: 5, decision: moderation_model.DecisionDismissed, decidedBy: m},
		{name: "cl2", reason: moderation_model.ReasonNoSource, created: 301, closed: 1},
		{name: "cl3", kind: moderation_model.CaseKindFork, repo: 2, reason: moderation_model.ReasonPlagiarism, created: 302, closed: 10, decision: moderation_model.DecisionRemoved, decidedBy: o},
	}
	for i := 1; i <= 11; i++ { // fillers, on a third article, the oldest of the open cases
		specs = append(specs, queueCase{name: fmt.Sprintf("fill%d", i), repo: 3, reason: moderation_model.ReasonOffTopicOrSpam, created: 200 + int64(i)})
	}
	byName := createQueueCases(t, casesRepo, specs)
	names := func(rows []*QueueRow) []string {
		index := make(map[int64]string, len(byName))
		for name, issue := range byName {
			index[issue.Index] = name
		}
		out := make([]string, len(rows))
		for i, r := range rows {
			out[i] = index[r.Index]
		}
		return out
	}
	allRows := func(t *testing.T, doer *user_model.User, opts QueueOptions) []*QueueRow {
		t.Helper()
		defer test.MockVariableValue(&setting.UI.IssuePagingNum, 100)()
		return queue(t, doer, opts).Rows
	}
	fills := []string{"fill11", "fill10", "fill9", "fill8", "fill7", "fill6", "fill5", "fill4", "fill3", "fill2", "fill1"}

	t.Run("Order", func(t *testing.T) {
		want := append([]string{"cs2", "cs1", "dl1", "mine2", "attn", "due1", "mine1", "high1", "high2"}, fills...)
		want = append(want, "due2", "norm1", "norm2", "fork1", "user1", "reop", "esc")
		assert.Equal(t, want, names(allRows(t, moderator, QueueOptions{})))

		// a site admin can act on the escalated case: it keeps its place among the High ones
		got := names(allRows(t, admin, QueueOptions{}))
		assert.Equal(t, []string{"cs2", "cs1", "dl1", "esc", "high1", "high2", "mine2"}, got[:7])
	})

	t.Run("Counts", func(t *testing.T) {
		view := queue(t, moderator, QueueOptions{})
		assert.Equal(t, moderation_model.QueueCounts{
			Open: 27, Mine: 5, MineOver24h: 3, Unassigned: 18, UnassignedOver24h: 13, DueIn7Days: 1, Overdue: 1,
		}, view.Summary.QueueCounts)
		assert.Equal(t, 10, view.Summary.Limit)
		assert.Equal(t, 5, view.Summary.RoomLeft)
		assert.Equal(t, QueueTabs{All: 27, Articles: 25, Forks: 1, Users: 1}, view.Tabs)
		assert.EqualValues(t, 27, view.Total)
		assert.Len(t, view.Rows, 10)

		// the summary ignores the filters; the tabs follow them, the kind left out
		view = queue(t, moderator, QueueOptions{State: moderation_model.QueueClosed, Kind: moderation_model.CaseKindFork})
		assert.EqualValues(t, 27, view.Summary.Open)
		assert.Equal(t, QueueTabs{All: 3, Articles: 2, Forks: 1}, view.Tabs)
		assert.Equal(t, []string{"cl3"}, names(view.Rows))

		view = queue(t, moderator, QueueOptions{State: moderation_model.QueueAll})
		assert.Equal(t, QueueTabs{All: 30, Articles: 27, Forks: 2, Users: 1}, view.Tabs)
	})

	t.Run("Closed", func(t *testing.T) {
		rows := allRows(t, moderator, QueueOptions{State: moderation_model.QueueClosed})
		assert.Equal(t, []string{"cl2", "cl1", "cl3"}, names(rows), "most recently closed first")
		assert.Equal(t, moderation_model.DecisionDismissed, rows[1].Decision)
		require.NotNil(t, rows[1].DecidedBy)
		assert.Equal(t, m, rows[1].DecidedBy.ID)
		assert.Nil(t, rows[0].DecidedBy, "a merged case has no decision of its own")
		assert.True(t, rows[0].IsClosed)
		assert.Empty(t, rows[0].Status)

		rows = allRows(t, moderator, QueueOptions{State: moderation_model.QueueAll})
		require.Len(t, rows, 30)
		assert.Equal(t, []string{"cs2", "cs1"}, names(rows[:2]), "open cases first")
		assert.Equal(t, []string{"cl2", "cl1", "cl3"}, names(rows[27:]))

		// sorted oldest first, the closed part sorts as the Closed view does
		rows = allRows(t, moderator, QueueOptions{State: moderation_model.QueueClosed, Sort: moderation_model.QueueSortOldest})
		assert.Equal(t, []string{"cl3", "cl2", "cl1"}, names(rows), "oldest first")
		rows = allRows(t, moderator, QueueOptions{State: moderation_model.QueueAll, Sort: moderation_model.QueueSortOldest})
		require.Len(t, rows, 30)
		assert.Equal(t, "fill11", names(rows)[0], "open cases first, longest waiting first")
		assert.Equal(t, []string{"cl3", "cl2", "cl1"}, names(rows[27:]))
	})

	t.Run("Filters", func(t *testing.T) {
		assert.Equal(t, []string{"dl1", "mine2", "attn", "due1", "mine1"},
			names(allRows(t, moderator, QueueOptions{Assignee: moderation_model.QueueAssignedMe})))
		assert.Len(t, allRows(t, moderator, QueueOptions{Assignee: moderation_model.QueueUnassigned}), 18)
		assert.Equal(t, []string{"user1"}, names(allRows(t, moderator, QueueOptions{Kind: moderation_model.CaseKindUser})))

		view := queue(t, moderator, QueueOptions{Page: 3})
		assert.Equal(t, 3, view.Page)
		assert.Equal(t, []string{"norm2", "fork1", "user1", "reop", "esc"}, names(view.Rows)[2:])
		view = queue(t, moderator, QueueOptions{Page: 4})
		assert.Empty(t, view.Rows)
		assert.False(t, view.NoMatch, "past the last page: the filters match cases")
		assert.EqualValues(t, 27, view.Total)
		view = queue(t, moderator, QueueOptions{Page: math.MaxInt/10 + 2}) // (page-1)*10 wraps negative
		assert.Empty(t, view.Rows, "a page whose offset overflows is past the last one")
	})

	t.Run("Rows", func(t *testing.T) {
		rows := map[string]*QueueRow{}
		for _, r := range allRows(t, moderator, QueueOptions{State: moderation_model.QueueAll}) {
			rows[names([]*QueueRow{r})[0]] = r
		}
		assert.Equal(t, HighChildSafety, rows["cs1"].HighWhy)
		assert.Equal(t, HighDeadlinePassed, rows["dl1"].HighWhy)
		assert.Equal(t, HighHarmful, rows["mine2"].HighWhy)
		assert.Equal(t, HighReports, rows["high2"].HighWhy)
		assert.False(t, rows["norm1"].High)
		assert.Empty(t, rows["norm1"].HighWhy)

		assert.Equal(t, moderation_model.AttentionNeedsReply, rows["attn"].Status)
		assert.Equal(t, StatusDeadlinePassed, rows["dl1"].Status)
		assert.Equal(t, StatusReopened, rows["reop"].Status)
		assert.Equal(t, StatusWaitingOwner, rows["due1"].Status)
		assert.Equal(t, StatusWaitingAdmin, rows["esc"].Status)
		assert.Empty(t, rows["norm1"].Status)

		assert.EqualValues(t, 3, rows["high2"].Reporters, "distinct, held reports left out")
		assert.Zero(t, rows["norm1"].Reporters)

		assert.Less(t, rows["reop"].WaitingSinceUnix, timeutil.TimeStampNow())
		assert.Greater(t, rows["reop"].WaitingSinceUnix, byName["reop"].CreatedUnix, "a reopened case waits from its reopening")

		require.NotNil(t, rows["mine1"].Assignee)
		assert.True(t, rows["mine1"].IsMine)
		assert.False(t, rows["cs2"].IsMine)
		assert.Nil(t, rows["cs1"].Assignee)
		assert.NotZero(t, rows["mine1"].ReturnsAtUnix)
		assert.Equal(t, rows["mine1"].ReturnsAtUnix-rows["mine1"].WaitingSinceUnix, timeutil.TimeStamp(48*hour), "assigned when opened")
		assert.Zero(t, rows["due1"].ReturnsAtUnix, "waiting on the owner")
		assert.Zero(t, rows["cs1"].ReturnsAtUnix, "unassigned")

		assert.Equal(t, QueuePart{SectionAnchor: "early-life", SectionTitle: "Early life"}, rows["mine1"].Part)
		assert.True(t, rows["cs1"].Part.IsWhole)
		require.NotNil(t, rows["cs1"].Article)
		assert.Equal(t, "example-subject", rows["cs1"].Article.Subject)
		assert.Equal(t, "user2", rows["cs1"].Article.Owner.Name)
		assert.Nil(t, rows["user1"].Article, "a user case has no article")
		assert.Equal(t, moderation_model.ReasonGroupHarmful, rows["cs1"].ReasonGroup)
		assert.False(t, rows["cs1"].FlaggedByForkana)
		assert.Equal(t, fmt.Sprintf("%s/-/moderation/cases/%d", setting.AppSubURL, byName["cs1"].Index), rows["cs1"].Link)
	})

	t.Run("AssignmentTimeout", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Moderation.AssignmentTimeout, 2*time.Hour)()
		view := queue(t, moderator, QueueOptions{})
		assert.Equal(t, 2, view.Summary.ReturnAfterHours)
		for _, r := range allRows(t, moderator, QueueOptions{}) {
			if names([]*QueueRow{r})[0] == "mine1" {
				assert.Equal(t, timeutil.TimeStamp(2*hour), r.ReturnsAtUnix-r.WaitingSinceUnix, "the setting, not 48 hours")
			}
		}
	})

	t.Run("Escalated", func(t *testing.T) {
		rows := allRows(t, moderator, QueueOptions{})
		esc := rows[len(rows)-1]
		assert.Equal(t, []string{"esc"}, names([]*QueueRow{esc}), "after the cases the moderator can act on")
		assert.False(t, esc.CanAct)
		assert.True(t, rows[0].CanAct)
		for _, r := range allRows(t, admin, QueueOptions{}) {
			if names([]*QueueRow{r})[0] == "high2" {
				assert.False(t, r.CanAct, "the admin reported it: their own case")
				continue
			}
			assert.True(t, r.CanAct, "a site admin can act on every case but their own")
		}
	})

	t.Run("AllClearAndNoMatch", func(t *testing.T) {
		view := queue(t, moderator, QueueOptions{Keywords: "nothing-is-called-this"})
		assert.True(t, view.NoMatch)
		assert.False(t, view.AllClear, "cases are open")
		assert.Empty(t, view.Rows)
	})

	t.Run("Search", func(t *testing.T) {
		search := func(words string) []string {
			return names(allRows(t, moderator, QueueOptions{Keywords: words}))
		}
		assert.Equal(t, []string{"mine1"}, search("early"), "section title")
		assert.Equal(t, []string{"mine1"}, search("EARLY life"), "every word, any case")
		assert.Equal(t, []string{"fork1"}, search("another"), "the article's subject")
		assert.Equal(t, fills, search("repo3"), "the article")
		assert.Equal(t, []string{"user1"}, search("user5"), "a user case's target")
		assert.Len(t, search("user2"), 15, "the article's owner")
		assert.Empty(t, search(queueSearchWord), "explanations aren't searched")
	})

	t.Run("Sorts", func(t *testing.T) {
		rows := names(allRows(t, moderator, QueueOptions{Sort: moderation_model.QueueSortOldest}))
		assert.Equal(t, "fill11", rows[0])
		assert.Equal(t, []string{"mine2", "reop", "esc"}, rows[len(rows)-3:], "reop waits from its reopening")

		rows = names(allRows(t, moderator, QueueOptions{Sort: moderation_model.QueueSortDeadline}))
		assert.Equal(t, []string{"dl1", "due1", "due2", "cs2", "cs1"}, rows[:5])
		assert.Equal(t, "esc", rows[len(rows)-1])
	})

	t.Run("GroupByArticle", func(t *testing.T) {
		view := queue(t, moderator, QueueOptions{Group: true})
		require.Len(t, view.Groups, 2)
		assert.EqualValues(t, 1, view.Groups[0].Article.Repo.ID)
		assert.Len(t, view.Groups[0].Rows, 9)
		assert.EqualValues(t, 3, view.Groups[1].Article.Repo.ID)
		assert.Equal(t, []string{"fill11"}, names(view.Groups[1].Rows))
		assert.Nil(t, queue(t, moderator, QueueOptions{}).Groups)
	})

	t.Run("QueryCount", func(t *testing.T) {
		counter := &queryCounter{}
		db.GetXORMEngineForTesting().AddHook(counter)
		t.Cleanup(func() { counter.active.Store(false) })
		count := func(pageSize, page int) int64 {
			defer test.MockVariableValue(&setting.UI.IssuePagingNum, pageSize)()
			// a request's context cache, as the web routes have
			reqCtx := cache.WithCacheContext(ctx)
			counter.n.Store(0)
			counter.active.Store(true)
			view, err := Queue(reqCtx, moderator, QueueOptions{State: moderation_model.QueueAll, Page: page})
			counter.active.Store(false)
			require.NoError(t, err)
			require.NotEmpty(t, view.Rows)
			return counter.n.Load()
		}
		// The last 2 rows, cl1 and cl3: two articles of two owners, and a decision. The 30 rows
		// hold three articles of the same two owners: the links cost a query per owner, not
		// per article.
		small := count(4, 8)
		assert.Equal(t, small, count(30, 1), "the same queries for 2 rows and for 30")
		assert.Positive(t, small)
	})
}

// createQueueCases creates the cases, returning their issues by name.
func createQueueCases(t *testing.T, casesRepo *repo_model.Repository, specs []queueCase) map[string]*issues_model.Issue {
	t.Helper()
	ctx := t.Context()
	now := int64(timeutil.TimeStampNow())
	ago := func(hours int64) int64 { return now - hours*hour }
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	byName := make(map[string]*issues_model.Issue, len(specs))
	labels, err := coreLabelsByName(ctx, casesRepo.OwnerID)
	require.NoError(t, err)
	caseLabel := labels[moderation_model.LabelTypeCase]
	require.NotNil(t, caseLabel)
	for _, s := range specs {
		issue := &issues_model.Issue{RepoID: casesRepo.ID, Repo: casesRepo, Title: "case", PosterID: admin.ID, Poster: admin}
		// labelled as SubmitReport does: the limit's count (CountOpenAssignedCases) reads it
		require.NoError(t, issues_model.NewIssue(ctx, casesRepo, issue, []int64{caseLabel.ID}, nil))
		kind := s.kind
		if kind == "" {
			kind = moderation_model.CaseKindArticle
		}
		repoID := s.repo
		if repoID == 0 && kind != moderation_model.CaseKindUser {
			repoID = 1
		}
		c := &moderation_model.Case{
			IssueID: issue.ID, Kind: kind, TargetRepoID: repoID, SectionAnchor: s.section, SectionTitle: s.title,
			Reason: s.reason, NeedsAdmin: s.needsAdmin, WaitingOn: s.waitingOn, Attention: s.attention,
			Decision: s.decision, DecidedBy: s.decidedBy,
		}
		if kind == moderation_model.CaseKindUser {
			c.TargetUserID = 5
		}
		require.NoError(t, moderation_model.InsertCase(ctx, c))

		var deadline, closedUnix int64
		if s.deadline != 0 {
			deadline = now + s.deadline*hour
		}
		if s.closed > 0 {
			closedUnix = ago(s.closed)
		}
		_, err := db.Exec(ctx, "UPDATE issue SET created_unix = ?, priority = ?, deadline_unix = ?, is_closed = ?, closed_unix = ? WHERE id = ?",
			ago(s.created), s.priority, deadline, s.closed > 0, closedUnix, issue.ID)
		require.NoError(t, err)
		var assigned, reopened, decided int64
		if s.assigned > 0 {
			assigned = ago(s.assigned)
		}
		if s.reopenedMinutes > 0 {
			reopened = now - s.reopenedMinutes*60
			decided = ago(s.created) // decided once, then reopened
		}
		if s.decidedBy > 0 {
			decided = closedUnix
		}
		_, err = db.Exec(ctx, "UPDATE moderation_case SET assigned_unix = ?, taken_unix = ?, reopened_unix = ?, decided_unix = ? WHERE issue_id = ?",
			assigned, assigned, reopened, decided, issue.ID)
		require.NoError(t, err)
		if s.assignee > 0 {
			_, _, err = issues_model.ToggleIssueAssignee(ctx, issue, admin, s.assignee)
			require.NoError(t, err)
		}

		for _, reporterID := range s.reporters {
			sub := &moderation_model.Submission{ReporterID: reporterID, ClientToken: uuid.NewString(), TargetRepoID: repoID}
			require.NoError(t, moderation_model.InsertSubmission(ctx, sub))
			require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{
				IssueID: queueReportID.Add(1), SubmissionID: sub.ID, CaseIssueID: issue.ID, ReporterID: reporterID, Reason: s.reason,
			}))
		}
		if len(s.reporters) > 0 {
			// a held report doesn't count, and an explanation isn't searched
			reason := &issues_model.Issue{RepoID: casesRepo.ID, Repo: casesRepo, Title: "report", PosterID: 2, Content: "It says " + queueSearchWord + "."}
			require.NoError(t, issues_model.NewIssue(ctx, casesRepo, reason, nil, nil))
			sub := &moderation_model.Submission{ReporterID: 2, ClientToken: uuid.NewString(), TargetRepoID: repoID}
			require.NoError(t, moderation_model.InsertSubmission(ctx, sub))
			require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{
				IssueID: reason.ID, SubmissionID: sub.ID, CaseIssueID: issue.ID, ReporterID: 2, Reason: s.reason, OnHold: true,
			}))
		}
		byName[s.name] = unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID})
	}
	return byName
}

func TestIsWaiting(t *testing.T) {
	for name, tc := range map[string]struct {
		c    moderation_model.Case
		want bool
	}{
		"Nothing":             {moderation_model.Case{}, false},
		"Owner":               {moderation_model.Case{WaitingOn: moderation_model.WaitingOnOwner}, true},
		"Admin":               {moderation_model.Case{WaitingOn: moderation_model.WaitingOnAdmin}, true},
		"EscalatedWithoutWho": {moderation_model.Case{NeedsAdmin: true}, true},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, isWaiting(&tc.c))
		})
	}
}

func TestQueueStatus(t *testing.T) {
	reopened := moderation_model.Case{ReopenedUnix: 2, DecidedUnix: 1}
	for name, tc := range map[string]struct {
		issue issues_model.Issue
		c     moderation_model.Case
		want  string
	}{
		"Closed":             {issues_model.Issue{IsClosed: true, Priority: PriorityDeadlinePassed}, moderation_model.Case{Attention: moderation_model.AttentionNeedsReply}, ""},
		"AttentionFirst":     {issues_model.Issue{Priority: PriorityDeadlinePassed}, moderation_model.Case{Attention: moderation_model.AttentionNeedsReply}, moderation_model.AttentionNeedsReply},
		"DeadlineOverReopen": {issues_model.Issue{Priority: PriorityDeadlinePassed}, reopened, StatusDeadlinePassed},
		"ReopenOverWaiting":  {issues_model.Issue{}, moderation_model.Case{ReopenedUnix: 2, DecidedUnix: 1, WaitingOn: moderation_model.WaitingOnOwner}, StatusReopened},
		"Escalated":          {issues_model.Issue{}, moderation_model.Case{NeedsAdmin: true}, StatusWaitingAdmin},
		"WaitingForAdmin":    {issues_model.Issue{}, moderation_model.Case{WaitingOn: moderation_model.WaitingOnAdmin}, StatusWaitingAdmin},
		"WaitingForOwner":    {issues_model.Issue{}, moderation_model.Case{WaitingOn: moderation_model.WaitingOnOwner}, StatusWaitingOwner},
		"Nothing":            {issues_model.Issue{Priority: PriorityHigh}, moderation_model.Case{}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, queueStatus(&tc.issue, &tc.c))
		})
	}
}

func TestHighWhy(t *testing.T) {
	for name, tc := range map[string]struct {
		priority int
		reason   moderation_model.Reason
		want     string
	}{
		"ChildSafety":    {PriorityChildSafety, moderation_model.ReasonChildSafety, HighChildSafety},
		"DeadlinePassed": {PriorityDeadlinePassed, moderation_model.ReasonDoxxing, HighDeadlinePassed},
		"Harmful":        {PriorityHigh, moderation_model.ReasonHateOrHarassment, HighHarmful},
		"Reports":        {PriorityHigh, moderation_model.ReasonNoSource, HighReports},
		"NormalHarmful":  {PriorityNormal, moderation_model.ReasonDoxxing, ""},
		"Normal":         {PriorityNormal, moderation_model.ReasonNoSource, ""},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, highWhy(tc.priority, tc.reason))
		})
	}
}

func TestDecider(t *testing.T) {
	users := map[int64]*user_model.User{4: {ID: 4, Name: "user4"}}
	assert.Nil(t, decider(users, 0), "no decision")
	assert.EqualValues(t, 4, decider(users, 4).ID)
	assert.True(t, decider(users, 99).IsGhost(), "a deleted moderator")
}
