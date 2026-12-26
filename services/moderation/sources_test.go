// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSourcesActions(t *testing.T) {
	f := setupAssignTest(t, "sources-moderation", "sources-cases")
	ctx := t.Context()
	noSource := moderation_model.ReasonNoSource
	request := func(t *testing.T) (*issues_model.Issue, *moderation_model.Submission) {
		t.Helper()
		f.reset(t)
		issue := createQueueCases(t, f.casesRepo, []queueCase{{name: "c", repo: 1, reason: noSource, created: 60, assignee: f.m.ID, assigned: 40}})["c"]
		_, sub := addReport(t, f.casesRepo, issue, noSource, 8, exactSub(10, "A claim."), false)
		_, err := ApplyDecision(ctx, f.m, issue.ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Source it.", Passages: []int64{sub.ID}})
		require.NoError(t, err)
		return issue, sub
	}
	view := func(t *testing.T, doer *user_model.User, id int64) *CaseSources {
		t.Helper()
		v, err := BuildCaseView(ctx, doer, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: id}), getCase(t, id))
		require.NoError(t, err)
		return v.Sources
	}
	actions := func(t *testing.T, id int64) (out []string) {
		t.Helper()
		for _, a := range auditOf(t, id)[1:] { // after Request sources
			out = append(out, string(a.Action)+" "+a.Summary)
		}
		return out
	}

	t.Run("Sourced", func(t *testing.T) {
		issue, sub := request(t)
		require.NoError(t, moderation_model.ReturnToModerator(ctx, issue.ID, moderation_model.AttentionSourceAdded, 1000))
		require.ErrorIs(t, MarkSourced(ctx, f.o, issue.ID, sub.ID, true), ErrNotYours)
		require.ErrorIs(t, MarkSourced(ctx, f.m, issue.ID, sub.ID+99, true), ErrBadPassages)
		assert.Empty(t, actions(t, issue.ID))

		require.NoError(t, MarkSourced(ctx, f.m, issue.ID, sub.ID, true))
		require.NoError(t, MarkSourced(ctx, f.m, issue.ID, sub.ID, true))
		assert.True(t, flaggedBlocksOf(t, issue.ID)[0].Sourced)
		got := getCase(t, issue.ID)
		assert.Equal(t, moderation_model.AttentionSourceAdded, got.Attention)
		assert.EqualValues(t, 1000, got.AssignedUnix)
		assert.Equal(t, []CaseSourcePassage{{SubmissionID: sub.ID, Quote: "A claim.", Sourced: true}}, view(t, f.m, issue.ID).Passages)
		require.NoError(t, MarkSourced(ctx, f.m, issue.ID, sub.ID, false))
		assert.False(t, flaggedBlocksOf(t, issue.ID)[0].Sourced)
		assert.Len(t, actions(t, issue.ID), 2, "marking it again changed nothing")
	})

	t.Run("KeepWaiting", func(t *testing.T) {
		issue, _ := request(t)
		assert.False(t, view(t, f.m, issue.ID).CanKeepWaiting, "it waits already")
		require.NoError(t, KeepWaiting(ctx, f.m, issue.ID))
		assert.Empty(t, actions(t, issue.ID))

		require.NoError(t, moderation_model.ReturnToModerator(ctx, issue.ID, moderation_model.AttentionSourceAdded, 1000))
		assert.True(t, view(t, f.m, issue.ID).CanKeepWaiting)
		assert.False(t, view(t, f.o, issue.ID).CanKeepWaiting)
		require.ErrorIs(t, KeepWaiting(ctx, f.o, issue.ID), ErrNotYours)
		require.NoError(t, KeepWaiting(ctx, f.m, issue.ID))
		got := getCase(t, issue.ID)
		assert.Equal(t, moderation_model.WaitingOnOwner, got.WaitingOn)
		assert.Empty(t, got.Attention)
		assert.True(t, awaitsSource(got), "the owner's next edit brings it back")
		assert.Equal(t, []string{"kept_waiting "}, actions(t, issue.ID))

		_, err := db.Exec(ctx, "UPDATE issue SET deadline_unix = 1000 WHERE id = ?", issue.ID)
		require.NoError(t, err)
		require.ErrorIs(t, KeepWaiting(ctx, f.m, issue.ID), ErrDeadlinePassed)
	})

	t.Run("NotRequested", func(t *testing.T) {
		f.reset(t)
		issue := createQueueCases(t, f.casesRepo, []queueCase{{name: "c", repo: 1, reason: noSource, created: 3, assignee: f.m.ID, assigned: 1}})["c"]
		require.ErrorIs(t, MarkSourced(ctx, f.m, issue.ID, 0, true), ErrSourcesNotRequested)
		require.ErrorIs(t, KeepWaiting(ctx, f.m, issue.ID), ErrSourcesNotRequested)
		assert.Nil(t, view(t, f.m, issue.ID))
	})

	t.Run("Closed", func(t *testing.T) {
		issue, sub := request(t)
		_, err := ApplyDecision(ctx, f.m, issue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Thanks."})
		require.NoError(t, err)
		require.ErrorIs(t, MarkSourced(ctx, f.m, issue.ID, sub.ID, true), ErrCaseClosed)
		require.ErrorIs(t, KeepWaiting(ctx, f.m, issue.ID), ErrCaseClosed)
		assert.Nil(t, view(t, f.m, issue.ID))
	})
}
