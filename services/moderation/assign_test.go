// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"sync"
	"testing"
	"time"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/organization"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/globallock"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
	org_service "code.gitea.io/gitea/services/org"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assignFixture is the moderation setup the assign and return tests share.
type assignFixture struct {
	casesRepo *repo_model.Repository
	admin     *user_model.User // a site admin, user1
	m         *user_model.User // a moderator, user4
	o         *user_model.User // another moderator, user5; owns repo4
}

// setupAssignTest sets moderation up under its own names (the setup leaves the cases repository
// on disk), with users 4 and 5 in the moderators team.
func setupAssignTest(t *testing.T, org, repo string) *assignFixture {
	t.Helper()
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	for _, restore := range []func(){
		test.MockVariableValue(&setting.Moderation.Enabled, true),
		test.MockVariableValue(&setting.Moderation.Org, org),
		test.MockVariableValue(&setting.Moderation.Repo, repo),
		test.MockVariableValue(&setting.Moderation.Team, "moderators"),
		test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 3),
		test.MockVariableValue(&setting.Moderation.AssignmentTimeout, 48*time.Hour),
	} {
		t.Cleanup(restore)
	}
	f := &assignFixture{
		admin: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}),
		m:     unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}),
		o:     unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}),
	}
	_, err := EnsureSetup(ctx, SetupOptions{Owner: f.admin})
	require.NoError(t, err)
	f.casesRepo, err = GetCasesRepo(ctx)
	require.NoError(t, err)
	orgUser, err := organization.GetOrgByName(ctx, org)
	require.NoError(t, err)
	team, err := organization.GetTeam(ctx, orgUser.ID, "moderators")
	require.NoError(t, err)
	require.NoError(t, org_service.AddTeamMember(ctx, team, f.m))
	require.NoError(t, org_service.AddTeamMember(ctx, team, f.o))
	return f
}

// reset closes every case of the cases repository and drops their assignees, so a subtest
// starts from an empty queue.
func (f *assignFixture) reset(t *testing.T) {
	t.Helper()
	_, err := db.Exec(t.Context(), "DELETE FROM issue_assignees WHERE issue_id IN (SELECT id FROM issue WHERE repo_id = ?)", f.casesRepo.ID)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), "UPDATE issue SET is_closed = ? WHERE repo_id = ?", true, f.casesRepo.ID)
	require.NoError(t, err)
}

func takenIDs(result *AssignResult) []int64 {
	ids := make([]int64, len(result.Taken))
	for i, issue := range result.Taken {
		ids[i] = issue.ID
	}
	return ids
}

func assigneeIDs(t *testing.T, issueID int64) []int64 {
	t.Helper()
	ids, err := issues_model.GetAssigneeIDsByIssue(t.Context(), issueID)
	require.NoError(t, err)
	return ids
}

func getCase(t *testing.T, issueID int64) *moderation_model.Case {
	t.Helper()
	c, err := moderation_model.GetCase(t.Context(), issueID)
	require.NoError(t, err)
	require.NotNil(t, c)
	return c
}

func auditOf(t *testing.T, issueID int64) []*moderation_model.Audit {
	t.Helper()
	entries, err := moderation_model.FindAuditByCase(t.Context(), issueID)
	require.NoError(t, err)
	return entries
}

func TestAssign(t *testing.T) {
	f := setupAssignTest(t, "assign-moderation", "assign-cases")
	ctx := t.Context()
	m, o, admin := f.m, f.o, f.admin
	cs := moderation_model.ReasonChildSafety
	spam := moderation_model.ReasonOffTopicOrSpam

	t.Run("TakeNextOrder", func(t *testing.T) {
		f.reset(t)
		defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 10)()
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "esc", reason: cs, priority: PriorityChildSafety, created: 1, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin},
			{name: "cs", reason: cs, priority: PriorityChildSafety, created: 2},
			{name: "held", reason: cs, priority: PriorityChildSafety, created: 3, assignee: o.ID},
			{name: "reported", reason: moderation_model.ReasonDoxxing, priority: PriorityHigh, created: 4, reporters: []int64{4}},
			{name: "oArticle", repo: 4, reason: moderation_model.ReasonDoxxing, priority: PriorityHigh, created: 5},
			{name: "high", reason: moderation_model.ReasonDoxxing, priority: PriorityHigh, created: 6},
			{name: "norm", reason: spam, created: 7},
		})
		// filters are only the page's: Take next always takes from the whole queue
		result, err := TakeNext(ctx, m, 2)
		require.NoError(t, err)
		assert.Equal(t, []int64{c["cs"].ID, c["high"].ID}, takenIDs(result), "the top of the priority order")
		assert.Equal(t, 2, result.Mine)
		assert.Equal(t, 8, result.RoomLeft)

		result, err = TakeNext(ctx, m, 10)
		require.NoError(t, err)
		assert.Equal(t, []int64{c["oArticle"].ID, c["norm"].ID}, takenIDs(result), "neither escalated, held nor reported by the doer")

		// the other moderator's own article, the escalated case even for an admin
		f.reset(t)
		c = createQueueCases(t, f.casesRepo, []queueCase{
			{name: "esc", reason: cs, priority: PriorityChildSafety, created: 1, needsAdmin: true},
			{name: "oArticle", repo: 4, reason: spam, created: 2},
			{name: "oUser", kind: moderation_model.CaseKindUser, reason: spam, created: 3}, // about user5
		})
		_, err = TakeNext(ctx, o, 5)
		require.ErrorIs(t, err, ErrNoneLeft, "their article and themselves are their own cases")
		result, err = TakeNext(ctx, admin, 5)
		require.NoError(t, err)
		assert.Equal(t, []int64{c["oUser"].ID, c["oArticle"].ID}, takenIDs(result), "longest waiting first; user5's own cases go to someone else")
		assert.Empty(t, assigneeIDs(t, c["esc"].ID), "Take next never takes an escalated case")
	})

	t.Run("TakeNextClamp", func(t *testing.T) {
		f.reset(t)
		createQueueCases(t, f.casesRepo, []queueCase{
			{name: "mine", reason: spam, created: 1, assignee: m.ID, assigned: 1},
			{name: "a", reason: spam, created: 2},
			{name: "b", reason: spam, created: 3},
			{name: "c", reason: spam, created: 4},
			{name: "d", reason: spam, created: 5},
		})
		result, err := TakeNext(ctx, m, 10)
		require.NoError(t, err)
		assert.Len(t, result.Taken, 2, "clamped to the room left")
		assert.Equal(t, 3, result.Mine)
		assert.Zero(t, result.RoomLeft)
		_, err = TakeNext(ctx, m, 1)
		require.ErrorIs(t, err, ErrAtLimit)
		_, err = TakeNext(ctx, m, 0)
		require.ErrorIs(t, err, util.ErrInvalidArgument)

		f.reset(t)
		_, err = TakeNext(ctx, m, 1)
		require.ErrorIs(t, err, ErrNoneLeft)
	})

	t.Run("TakeNextKeepsWhatItTook", func(t *testing.T) {
		// The second case's lock is held, and the request is cancelled once the first case is
		// taken: the answer lists the first case rather than an error.
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "a", reason: spam, created: 2},
			{name: "b", reason: spam, created: 1},
		})
		release, err := globallock.Lock(ctx, assignLockKey(c["b"].ID))
		require.NoError(t, err)
		defer release()
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan struct{})
		var result *AssignResult
		go func() {
			defer close(done)
			result, err = TakeNext(reqCtx, m, 2)
		}()
		require.Eventually(t, func() bool { return len(assigneeIDs(t, c["a"].ID)) == 1 }, 5*time.Second, 10*time.Millisecond)
		cancel()
		<-done
		require.NoError(t, err)
		assert.Equal(t, []int64{c["a"].ID}, takenIDs(result))
		assert.Equal(t, 1, result.Mine)
		assert.Empty(t, assigneeIDs(t, c["b"].ID))
	})

	t.Run("AssignToMe", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "free", reason: spam, created: 1, attention: moderation_model.AttentionNeedsReply},
			{name: "held", reason: spam, created: 2, assignee: o.ID},
			{name: "closed", reason: spam, created: 3, closed: 1},
			{name: "esc", reason: spam, created: 4, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin},
			{name: "reportedByM", reason: spam, created: 5, reporters: []int64{4}},
			{name: "reportedByAdmin", reason: spam, created: 6, reporters: []int64{1}},
		})
		before := timeutil.TimeStampNow()
		result, err := AssignToMe(ctx, m, c["free"].ID)
		require.NoError(t, err)
		assert.Equal(t, []int64{c["free"].ID}, takenIDs(result))
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, c["free"].ID))
		got := getCase(t, c["free"].ID)
		assert.GreaterOrEqual(t, got.AssignedUnix, before)
		assert.Equal(t, got.AssignedUnix, got.TakenUnix)
		assert.Equal(t, moderation_model.AttentionNeedsReply, got.Attention, "taking a case isn't acting on it")
		entries := auditOf(t, c["free"].ID)
		require.Len(t, entries, 1)
		assert.Equal(t, moderation_model.AuditTaken, entries[0].Action)
		assert.Equal(t, moderation_model.ActorModerator, entries[0].ActorRole)
		assert.Equal(t, m.ID, entries[0].ActorID)
		assert.Equal(t, 1, unittest.GetCount(t, &issues_model.Comment{IssueID: c["free"].ID, Type: issues_model.CommentTypeAssignees}), "the timeline comment")
		assert.Zero(t, unittest.GetCount(t, &activities_model.Notification{IssueID: c["free"].ID}), "no stock notification")

		for name, tc := range map[string]struct {
			doer *user_model.User
			want error
		}{
			"free":            {m, ErrAlreadyAssigned}, // the doer's own already
			"held":            {m, ErrAlreadyAssigned},
			"closed":          {m, ErrCaseClosed},
			"esc":             {m, ErrEscalated},
			"reportedByM":     {m, ErrOwnCase},
			"reportedByAdmin": {admin, ErrOwnCase},
		} {
			_, err := AssignToMe(ctx, tc.doer, c[name].ID)
			require.ErrorIs(t, err, tc.want, name)
		}
		assert.Empty(t, auditOf(t, c["held"].ID), "a refusal writes nothing")

		result, err = AssignToMe(ctx, admin, c["esc"].ID)
		require.NoError(t, err, "a site admin can take an escalated case")
		assert.Equal(t, moderation_model.ActorAdmin, auditOf(t, c["esc"].ID)[0].ActorRole)
		assert.Equal(t, 1, result.Mine)

		_, err = AssignToMe(ctx, m, 1) // repo1's issue #1: not a case
		require.ErrorIs(t, err, util.ErrNotExist)
		_, err = AssignToMe(ctx, &user_model.User{ID: 2, Name: "user2", IsActive: true}, c["held"].ID)
		require.ErrorIs(t, err, util.ErrPermissionDenied)

		f.reset(t)
		c = createQueueCases(t, f.casesRepo, []queueCase{
			{name: "a", reason: spam, created: 1, assignee: m.ID},
			{name: "b", reason: spam, created: 2, assignee: m.ID},
			{name: "c", reason: spam, created: 3, assignee: m.ID},
			{name: "d", reason: spam, created: 4},
		})
		_, err = AssignToMe(ctx, m, c["d"].ID)
		require.ErrorIs(t, err, ErrAtLimit)
	})

	t.Run("UnassignMe", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "waiting", reason: spam, created: 10, assignee: m.ID, assigned: 5, waitingOn: moderation_model.WaitingOnOwner, attention: moderation_model.AttentionSourceAdded},
			{name: "theirs", reason: spam, created: 2, assignee: o.ID, assigned: 1},
			{name: "closed", reason: spam, created: 3, assignee: m.ID, closed: 1},
		})
		result, err := UnassignMe(ctx, m, c["waiting"].ID)
		require.NoError(t, err)
		assert.Empty(t, result.Taken)
		assert.Zero(t, result.Mine, "the closed case doesn't count")
		assert.Empty(t, assigneeIDs(t, c["waiting"].ID))
		got := getCase(t, c["waiting"].ID)
		assert.Zero(t, got.AssignedUnix)
		assert.Zero(t, got.TakenUnix)
		assert.Equal(t, moderation_model.WaitingOnOwner, got.WaitingOn, "still waiting, back in the queue")
		assert.Equal(t, moderation_model.AttentionSourceAdded, got.Attention)
		entries := auditOf(t, c["waiting"].ID)
		require.Len(t, entries, 1)
		assert.Equal(t, moderation_model.AuditReturnedToQueue, entries[0].Action)
		assert.Equal(t, "released", entries[0].Summary)

		// a co-assignee unassigning leaves the case held, with its timer
		theirs := c["theirs"]
		require.NoError(t, theirs.LoadAssignees(ctx))
		_, _, err = issues_model.ToggleIssueAssignee(ctx, theirs, admin, m.ID)
		require.NoError(t, err)
		_, err = UnassignMe(ctx, m, theirs.ID)
		require.NoError(t, err)
		assert.Equal(t, []int64{o.ID}, assigneeIDs(t, theirs.ID))
		assert.NotZero(t, getCase(t, theirs.ID).AssignedUnix, "still held by the other moderator")

		_, err = UnassignMe(ctx, m, c["theirs"].ID)
		require.ErrorIs(t, err, ErrNotYours)
		_, err = UnassignMe(ctx, m, c["waiting"].ID)
		require.ErrorIs(t, err, ErrNotYours, "no longer theirs")
		_, err = UnassignMe(ctx, m, c["closed"].ID)
		require.ErrorIs(t, err, ErrCaseClosed)
	})

	t.Run("WaitingCountsTowardLimit", func(t *testing.T) {
		f.reset(t)
		defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 2)()
		createQueueCases(t, f.casesRepo, []queueCase{
			{name: "mine", reason: spam, created: 1, assignee: m.ID},
			{name: "waiting", reason: spam, created: 2, assignee: m.ID, waitingOn: moderation_model.WaitingOnOwner},
			{name: "free", reason: spam, created: 3},
		})
		_, err := TakeNext(ctx, m, 1)
		require.ErrorIs(t, err, ErrAtLimit)
	})

	t.Run("OwnCases", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "reportedByM", reason: spam, created: 1, reporters: []int64{4}},
			{name: "oArticle", repo: 4, reason: spam, created: 2},
			{name: "other", reason: spam, created: 3},
		})
		canAct := func(doer *user_model.User) map[int64]bool {
			view, err := Queue(ctx, doer, QueueOptions{})
			require.NoError(t, err)
			out := map[int64]bool{}
			for _, r := range view.Rows {
				out[r.Index] = r.CanAct
			}
			return out
		}
		forM, forO := canAct(m), canAct(o)
		assert.False(t, forM[c["reportedByM"].Index])
		assert.True(t, forO[c["reportedByM"].Index])
		assert.True(t, forM[c["oArticle"].Index])
		assert.False(t, forO[c["oArticle"].Index])
		assert.True(t, forM[c["other"].Index])
		assert.True(t, forO[c["other"].Index])
	})

	t.Run("QueueAfterTake", func(t *testing.T) {
		f.reset(t)
		defer test.MockVariableValue(&setting.Moderation.AssignmentTimeout, time.Hour)()
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "free", reason: spam, created: 1}})
		_, err := AssignToMe(ctx, m, c["free"].ID)
		require.NoError(t, err)
		view, err := Queue(ctx, m, QueueOptions{})
		require.NoError(t, err)
		require.Len(t, view.Rows, 1)
		row := view.Rows[0]
		assert.True(t, row.IsMine)
		assert.NotZero(t, row.TakenUnix)
		assert.Equal(t, row.TakenUnix+timeutil.TimeStamp(hour), row.ReturnsAtUnix, "the setting, not 48 hours")
	})

	t.Run("Race", func(t *testing.T) {
		// Two moderators, each one case under the limit, take the last two free cases at once.
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "m1", reason: spam, created: 1, assignee: m.ID},
			{name: "m2", reason: spam, created: 2, assignee: m.ID},
			{name: "o1", reason: spam, created: 3, assignee: o.ID},
			{name: "o2", reason: spam, created: 4, assignee: o.ID},
			{name: "free1", reason: spam, created: 5},
			{name: "free2", reason: spam, created: 6},
		})
		var wg sync.WaitGroup
		results := make([]*AssignResult, 4)
		errs := make([]error, 4)
		doers := []*user_model.User{m, o, m, o} // each sends Take next twice
		for i, doer := range doers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				results[i], errs[i] = TakeNext(ctx, doer, 5)
			}()
		}
		wg.Wait()
		taken := map[int64]int{}
		for i := range doers {
			if errs[i] != nil {
				require.ErrorIs(t, errs[i], ErrAtLimit, "the second request of each moderator")
				continue
			}
			for _, id := range takenIDs(results[i]) {
				taken[id]++
			}
		}
		assert.Equal(t, map[int64]int{c["free1"].ID: 1, c["free2"].ID: 1}, taken, "each free case taken by exactly one")
		for _, name := range []string{"free1", "free2"} {
			assert.Len(t, assigneeIDs(t, c[name].ID), 1, name)
		}
		for _, doer := range []*user_model.User{m, o} {
			n, err := moderation_model.CountOpenAssignedCases(ctx, doer.ID)
			require.NoError(t, err)
			assert.EqualValues(t, 3, n, "never above the limit")
		}
	})
}
