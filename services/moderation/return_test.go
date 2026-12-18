// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"
	"time"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	"code.gitea.io/gitea/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReturnStaleAssignments(t *testing.T) {
	f := setupAssignTest(t, "return-moderation", "return-cases")
	ctx := t.Context()
	m := f.m
	spam := moderation_model.ReasonOffTopicOrSpam
	assignComments := func(issueID int64) int {
		return unittest.GetCount(t, &issues_model.Comment{IssueID: issueID, Type: issues_model.CommentTypeAssignees})
	}

	t.Run("Returns", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "stale", reason: spam, created: 60, assignee: m.ID, assigned: 49},
			{name: "fresh", reason: spam, created: 60, assignee: m.ID, assigned: 1},
			{name: "waiting", reason: spam, created: 60, assignee: m.ID, assigned: 49, waitingOn: moderation_model.WaitingOnOwner},
			{name: "escalated", reason: spam, created: 60, assignee: m.ID, assigned: 49, needsAdmin: true},
			{name: "closed", reason: spam, created: 60, assignee: m.ID, assigned: 49, closed: 1},
			{name: "noTimer", reason: spam, created: 60, assignee: m.ID}, // assigned before the assignment timer existed
		})
		comments := assignComments(c["stale"].ID)

		n, err := ReturnStaleAssignments(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Empty(t, assigneeIDs(t, c["stale"].ID))
		got := getCase(t, c["stale"].ID)
		assert.Zero(t, got.AssignedUnix)
		assert.Zero(t, got.TakenUnix)
		assert.Equal(t, comments, assignComments(c["stale"].ID), "no timeline comment")
		entries := auditOf(t, c["stale"].ID)
		require.Len(t, entries, 1)
		assert.Equal(t, moderation_model.AuditReturnedToQueue, entries[0].Action)
		assert.Equal(t, "timeout", entries[0].Summary)
		assert.Equal(t, moderation_model.ActorAutomatic, entries[0].ActorRole)
		assert.Zero(t, entries[0].ActorID)

		for _, name := range []string{"fresh", "waiting", "escalated", "closed", "noTimer"} {
			assert.Equal(t, []int64{m.ID}, assigneeIDs(t, c[name].ID), name)
		}

		n, err = ReturnStaleAssignments(ctx)
		require.NoError(t, err)
		assert.Zero(t, n, "nothing left to return")
	})

	t.Run("TheSetting", func(t *testing.T) {
		f.reset(t)
		defer test.MockVariableValue(&setting.Moderation.AssignmentTimeout, 2*time.Hour)()
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: spam, created: 5, assignee: m.ID, assigned: 3}})
		n, err := ReturnStaleAssignments(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n, "older than ASSIGNMENT_TIMEOUT, not 48 hours")
		assert.Empty(t, assigneeIDs(t, c["a"].ID))
	})

	t.Run("RetakenBeforeTheLock", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: spam, created: 60, assignee: m.ID, assigned: 49}})
		before := timeutil.TimeStampNow().AddDuration(-setting.Moderation.AssignmentTimeout)
		stale, err := moderation_model.FindStaleCaseIDs(ctx, before, 10)
		require.NoError(t, err)
		require.Equal(t, []int64{c["a"].ID}, stale)

		// The moderator acts on it between the selection and the lock.
		require.NoError(t, moderation_model.RestartAssignmentTimer(ctx, c["a"].ID, timeutil.TimeStampNow()))
		ok, err := returnStaleCase(ctx, c["a"].ID, before)
		require.NoError(t, err)
		assert.False(t, ok)
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, c["a"].ID))

		// Another moderator took it over in between: their timer is new.
		require.NoError(t, moderation_model.RemoveCaseAssignees(ctx, c["a"].ID))
		_, err = AssignToMe(ctx, f.o, c["a"].ID)
		require.NoError(t, err)
		ok, err = returnStaleCase(ctx, c["a"].ID, before)
		require.NoError(t, err)
		assert.False(t, ok, "taken again since it was selected")
		assert.Equal(t, []int64{f.o.ID}, assigneeIDs(t, c["a"].ID))
	})

	t.Run("EveryAssigneeGoes", func(t *testing.T) {
		// One assignee is the rule, but a case that has two must not keep the second one with
		// no timer.
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: spam, created: 60, assignee: m.ID, assigned: 49}})
		issue := c["a"]
		require.NoError(t, issue.LoadAssignees(ctx))
		_, _, err := issues_model.ToggleIssueAssignee(ctx, issue, f.admin, f.o.ID)
		require.NoError(t, err)
		require.Len(t, assigneeIDs(t, issue.ID), 2)

		n, err := ReturnStaleAssignments(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n, "listed once")
		assert.Empty(t, assigneeIDs(t, issue.ID))
		require.Len(t, auditOf(t, issue.ID), 1)
	})

	t.Run("ReturnToModeratorRestartsTheClock", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "a", reason: spam, created: 60, assignee: m.ID, assigned: 49, waitingOn: moderation_model.WaitingOnOwner},
		})
		require.NoError(t, moderation_model.ReturnToModerator(ctx, c["a"].ID, moderation_model.AttentionNeedsReply, timeutil.TimeStampNow()))
		n, err := ReturnStaleAssignments(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, c["a"].ID))
	})

	t.Run("OffWhileModerationIsOff", func(t *testing.T) {
		f.reset(t)
		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: spam, created: 60, assignee: m.ID, assigned: 49}})
		n, err := ReturnStaleAssignments(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}
