// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"sync"
	"testing"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAssignTo(t *testing.T) {
	f := setupAssignTest(t, "assignto-moderation", "assignto-cases")
	ctx := t.Context()
	m, o, admin := f.m, f.o, f.admin
	spam := moderation_model.ReasonOffTopicOrSpam
	comments := func(t *testing.T, issueID int64) int {
		t.Helper()
		return unittest.GetCount(t, &issues_model.Comment{IssueID: issueID, Type: issues_model.CommentTypeAssignees})
	}

	t.Run("GiveAndTakeBack", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "free", reason: spam, created: 3}})
		id := c["free"].ID

		res, err := AssignTo(ctx, m, id, o.ID)
		require.NoError(t, err)
		assert.Equal(t, o.ID, res.Assignee.ID)
		assert.Nil(t, res.Previous)
		assert.Equal(t, []int64{o.ID}, assigneeIDs(t, id))
		first := getCase(t, id)
		assert.NotZero(t, first.AssignedUnix, "the new holder's timer starts")
		audit := auditOf(t, id)
		require.Len(t, audit, 1)
		assert.Equal(t, moderation_model.AuditAssigned, audit[0].Action)
		assert.Equal(t, "to:5", audit[0].Summary)
		assert.Equal(t, m.ID, audit[0].ActorID, "the moderator who gave it")
		assert.Equal(t, 1, comments(t, id))

		// reassigned by an admin: the old holder comes off, the new one gets a full timer
		_, err = db.Exec(ctx, "UPDATE moderation_case SET assigned_unix = 1 WHERE issue_id = ?", id)
		require.NoError(t, err)
		res, err = AssignTo(ctx, admin, id, m.ID)
		require.NoError(t, err)
		assert.Equal(t, o.ID, res.Previous.ID, "for Undo")
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, id))
		assert.GreaterOrEqual(t, getCase(t, id).AssignedUnix, first.AssignedUnix, "restarted, not the 1 set above")
		assert.Equal(t, 3, comments(t, id), "o removed, m added")
		assert.Equal(t, moderation_model.ActorAdmin, auditOf(t, id)[1].ActorRole)
		assert.Equal(t, "to:4 from:5", auditOf(t, id)[1].Summary, "who held it before")

		// back to the queue, from whoever holds it
		res, err = AssignTo(ctx, o, id, 0)
		require.NoError(t, err)
		assert.Nil(t, res.Assignee)
		assert.Equal(t, m.ID, res.Previous.ID)
		assert.Empty(t, assigneeIDs(t, id))
		assert.Zero(t, getCase(t, id).AssignedUnix)
		last := auditOf(t, id)[2]
		assert.Equal(t, moderation_model.AuditReturnedToQueue, last.Action)
		assert.Equal(t, "from:4", last.Summary, "taken off m by o")

		// unassigning an unassigned case changes nothing
		res, err = AssignTo(ctx, o, id, 0)
		require.NoError(t, err)
		assert.Nil(t, res.Previous)
		assert.Len(t, auditOf(t, id), 3)

		// to oneself: a take
		_, err = AssignTo(ctx, o, id, o.ID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.AuditTaken, auditOf(t, id)[3].Action)
		assert.Empty(t, auditOf(t, id)[3].Summary, "nobody held it")

		// the holder gives it back: as Unassign me
		_, err = AssignTo(ctx, o, id, 0)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.AuditSummaryReleased, auditOf(t, id)[4].Summary)

		assert.Zero(t, unittest.GetCount(t, &activities_model.Notification{IssueID: id}), "no stock notification")
	})

	t.Run("Refusals", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "free", reason: spam, created: 3},
			{name: "held", reason: spam, created: 3, assignee: o.ID},
			{name: "esc", reason: spam, created: 3, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin},
			{name: "oArticle", repo: 4, reason: spam, created: 3}, // repository 4 is user5's (o)
			{name: "closed", reason: spam, created: 3, closed: 1},
		})
		_, err := AssignTo(ctx, m, c["free"].ID, 2)
		assert.ErrorIs(t, err, ErrNotModerator, "user2 isn't in the team")
		_, err = AssignTo(ctx, m, c["free"].ID, 99999)
		assert.ErrorIs(t, err, ErrNotModerator)
		_, err = AssignTo(ctx, m, c["held"].ID, o.ID)
		assert.ErrorIs(t, err, ErrTargetHolds)
		_, err = AssignTo(ctx, m, c["esc"].ID, o.ID)
		assert.ErrorIs(t, err, ErrCannotAct, "only a site admin moves an escalated case")
		_, err = AssignTo(ctx, admin, c["esc"].ID, o.ID)
		assert.ErrorIs(t, err, ErrTargetNotAdmin)
		_, err = AssignTo(ctx, m, c["esc"].ID, m.ID)
		assert.ErrorIs(t, err, ErrEscalated, "to oneself: Assign to me's error")
		_, err = AssignTo(ctx, m, c["oArticle"].ID, o.ID)
		assert.ErrorIs(t, err, ErrTargetOwnCase)
		_, err = AssignTo(ctx, m, c["closed"].ID, o.ID)
		assert.ErrorIs(t, err, ErrCaseClosed)
		_, err = AssignTo(ctx, &user_model.User{ID: 2, IsActive: true}, c["free"].ID, o.ID)
		assert.ErrorIs(t, err, util.ErrPermissionDenied, "only moderators")

		res, err := AssignTo(ctx, admin, c["esc"].ID, admin.ID)
		require.NoError(t, err)
		assert.Equal(t, admin.ID, res.Assignee.ID, "an escalated case can go to a site admin")
		_, err = AssignTo(ctx, m, c["esc"].ID, 0)
		assert.ErrorIs(t, err, ErrCannotAct, "a moderator can't take it off the admin")

		// the article's owner doesn't choose who reviews it, nor sends it back
		_, err = AssignTo(ctx, o, c["oArticle"].ID, m.ID)
		assert.ErrorIs(t, err, ErrCannotAct)
		_, err = AssignTo(ctx, m, c["oArticle"].ID, m.ID)
		require.NoError(t, err)
		_, err = AssignTo(ctx, o, c["oArticle"].ID, 0)
		assert.ErrorIs(t, err, ErrCannotAct)
		_, err = AssignTo(ctx, m, c["oArticle"].ID, 0)
		require.NoError(t, err, "its holder can always give it back")

		// o holds "held"; at the limit of 3 they can't be given more
		more := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "o2", reason: spam, created: 3, assignee: o.ID},
			{name: "o3", reason: spam, created: 3, assignee: o.ID},
		})
		require.NotEmpty(t, more)
		_, err = AssignTo(ctx, m, c["free"].ID, o.ID)
		assert.ErrorIs(t, err, ErrTargetAtLimit)
		assert.Empty(t, assigneeIDs(t, c["free"].ID))
	})

	t.Run("Race", func(t *testing.T) {
		// Two moderators give one case to two others at once: it ends with one holder.
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "free", reason: spam, created: 3}})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, pair := range [][2]*user_model.User{{m, o}, {o, admin}} {
			wg.Go(func() {
				_, errs[i] = AssignTo(ctx, pair[0], c["free"].ID, pair[1].ID)
			})
		}
		wg.Wait()
		for _, err := range errs {
			require.NoError(t, err, "the second one reassigns")
		}
		assert.Len(t, assigneeIDs(t, c["free"].ID), 1)
	})

	t.Run("ListModerators", func(t *testing.T) {
		f.reset(t)
		createQueueCases(t, f.casesRepo, []queueCase{
			{name: "a", reason: spam, created: 3, assignee: o.ID},
			{name: "b", reason: spam, created: 3, assignee: o.ID},
			{name: "c", reason: spam, created: 3, assignee: o.ID},
		})
		list, err := ListModerators(ctx)
		require.NoError(t, err)
		byID := map[int64]*ModeratorChoice{}
		for _, ch := range list {
			byID[ch.User.ID] = ch
		}
		for _, u := range []*user_model.User{admin, m, o} {
			require.Contains(t, byID, u.ID)
		}
		assert.NotContains(t, byID, int64(2), "not a moderator")
		assert.Equal(t, 3, byID[o.ID].Mine)
		assert.True(t, byID[o.ID].AtLimit)
		assert.False(t, byID[m.ID].AtLimit)
	})
}
