// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckDeadlines(t *testing.T) {
	f := setupAssignTest(t, "deadline-moderation", "deadline-cases")
	ctx := t.Context()
	noSource := moderation_model.ReasonNoSource
	requested := moderation_model.DecisionSourcesRequested
	owner := moderation_model.WaitingOnOwner
	priority := func(t *testing.T, issue *issues_model.Issue) int {
		t.Helper()
		return unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issue.ID}).Priority
	}

	t.Run("Returns", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "passed", reason: noSource, created: 400, assignee: f.m.ID, assigned: 399, decision: requested, waitingOn: owner, deadline: -1},
			{name: "raised", reason: noSource, priority: 2, created: 400, assignee: f.m.ID, assigned: 399, decision: requested, waitingOn: owner, deadline: -1},
			{name: "child", reason: moderation_model.ReasonChildSafety, priority: 3, created: 400, assignee: f.m.ID, assigned: 399, decision: requested, waitingOn: owner, deadline: -1},
			{name: "admin", reason: noSource, created: 400, assignee: f.m.ID, assigned: 1, decision: requested, attention: moderation_model.AttentionAdminDecided, deadline: -1},
			{name: "nobody", reason: noSource, created: 400, decision: requested, waitingOn: owner, deadline: -1},
			{name: "sourced", reason: noSource, created: 400, assignee: f.m.ID, assigned: 1, decision: requested, attention: moderation_model.AttentionSourceAdded, deadline: -1},
			{name: "replied", reason: noSource, created: 400, assignee: f.m.ID, assigned: 1, decision: requested, attention: moderation_model.AttentionNeedsReply, deadline: -1},
			{name: "later", reason: noSource, created: 400, assignee: f.m.ID, assigned: 399, decision: requested, waitingOn: owner, deadline: 1},
			{name: "closed", reason: noSource, created: 400, decision: requested, deadline: -1, closed: 1},
			{name: "escalated", reason: noSource, created: 400, assignee: f.m.ID, assigned: 1, decision: moderation_model.DecisionEscalated, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, deadline: -1},
			{name: "undecided", reason: noSource, created: 400, assignee: f.m.ID, assigned: 1, deadline: -1},
		})
		// child safety only counts with a report not on hold
		addReasonIssues(t, f.casesRepo, c["child"], moderation_model.ReasonChildSafety, []int64{8}, false)
		n, err := CheckDeadlines(ctx)
		require.NoError(t, err)
		assert.Equal(t, 7, n)

		for _, name := range []string{"passed", "raised", "child", "admin", "nobody"} {
			got := getCase(t, c[name].ID)
			assert.Equal(t, moderation_model.AttentionDeadlinePassed, got.Attention, name)
			assert.Empty(t, got.WaitingOn, name)
			entries := auditOf(t, c[name].ID)
			require.Len(t, entries, 1, name)
			assert.Equal(t, moderation_model.AuditReturnedToModerator, entries[0].Action)
			assert.Equal(t, moderation_model.AttentionDeadlinePassed, entries[0].Summary)
			assert.Equal(t, moderation_model.ActorAutomatic, entries[0].ActorRole)
			assert.Zero(t, entries[0].ActorID)
		}
		assert.Equal(t, []int64{f.m.ID}, assigneeIDs(t, c["passed"].ID), "its moderator keeps it")
		assert.Equal(t, PriorityDeadlinePassed, priority(t, c["passed"]))
		assert.Equal(t, PriorityDeadlinePassed, priority(t, c["nobody"]))
		assert.Equal(t, PriorityChildSafety, priority(t, c["child"]))

		assert.Equal(t, moderation_model.AttentionSourceAdded, getCase(t, c["sourced"].ID).Attention, "it says more than the deadline")
		assert.Equal(t, PriorityDeadlinePassed, priority(t, c["sourced"]))
		assert.Empty(t, auditOf(t, c["sourced"].ID))
		assert.Equal(t, moderation_model.AttentionNeedsReply, getCase(t, c["replied"].ID).Attention)
		assert.Equal(t, PriorityDeadlinePassed, priority(t, c["replied"]))
		for _, name := range []string{"later", "closed", "escalated", "undecided"} {
			assert.Empty(t, getCase(t, c[name].ID).Attention, name)
			assert.Zero(t, priority(t, c[name]), name)
			assert.Empty(t, auditOf(t, c[name].ID), name)
		}

		// Its moderator's next action clears the attention: the case doesn't come back again.
		require.NoError(t, moderation_model.ClearAttention(ctx, c["passed"].ID))
		n, err = CheckDeadlines(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Empty(t, getCase(t, c["passed"].ID).Attention)
	})

	t.Run("RequestedAgainAfterAReopen", func(t *testing.T) {
		// An entry from before the decision isn't about this deadline.
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: noSource, created: 400, assignee: f.m.ID, assigned: 1, decision: requested, waitingOn: owner, deadline: -1}})
		_, err := CheckDeadlines(ctx)
		require.NoError(t, err)
		require.Len(t, auditOf(t, c["a"].ID), 1)
		_, err = db.Exec(ctx, "UPDATE moderation_audit SET created_unix = created_unix - 100 WHERE case_issue_id = ?", c["a"].ID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE moderation_case SET decided_unix = ?, attention = '' WHERE issue_id = ?", int64(auditOf(t, c["a"].ID)[0].CreatedUnix)+50, c["a"].ID)
		require.NoError(t, err)
		n, err := CheckDeadlines(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Len(t, auditOf(t, c["a"].ID), 2)
	})

	t.Run("DecidedBeforeTheLock", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: noSource, created: 400, decision: requested, deadline: -1, closed: 1}})
		ok, err := passDeadline(ctx, c["a"].ID)
		require.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("OffWhileModerationIsOff", func(t *testing.T) {
		f.reset(t)
		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		createQueueCases(t, f.casesRepo, []queueCase{{name: "a", reason: noSource, created: 400, decision: requested, deadline: -1}})
		n, err := CheckDeadlines(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}
