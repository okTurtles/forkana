// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package activities_test

import (
	"testing"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/db"
	"code.gitea.io/gitea/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModerationNotifications(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	// an issue and a comment on it: what the rows point at must never be loaded
	const issueID, commentID, repoID = int64(1), int64(2), int64(1)
	outcome := []activities_model.ModerationOutcome{{UserID: 5, RepoID: repoID, IssueID: issueID}}
	load := func(t *testing.T, source activities_model.NotificationSource, userID int64) *activities_model.Notification {
		t.Helper()
		return unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{Source: source, UserID: userID, IssueID: issueID}, unittest.OrderBy("id DESC"))
	}
	setRow := func(t *testing.T, id int64, status activities_model.NotificationStatus) {
		t.Helper()
		_, err := db.Exec(ctx, "UPDATE notification SET status = ?, updated_unix = 1000 WHERE id = ?", status, id)
		require.NoError(t, err)
	}

	require.NoError(t, activities_model.CreateModerationAlerts(ctx, []int64{2}, repoID, issueID, commentID))
	require.NoError(t, activities_model.SaveModerationOutcomes(ctx, outcome))
	alert := load(t, activities_model.NotificationSourceModeration, 2)
	sent := load(t, activities_model.NotificationSourceModerationOutcome, 5)

	t.Run("NothingPrivateIsLoaded", func(t *testing.T) {
		nl := activities_model.NotificationList{alert, sent}
		require.NoError(t, nl.LoadAttributes(ctx))
		failures, err := nl.LoadIssues(ctx)
		require.NoError(t, err)
		assert.Empty(t, failures)
		for _, n := range nl {
			require.NoError(t, n.LoadAttributes(ctx))
			assert.Nil(t, n.Issue)
			assert.Nil(t, n.Comment)
			assert.Zero(t, n.UpdatedBy, "the moderator isn't named")
			assert.Equal(t, n.Repository.LinkCtx(ctx), n.Link(ctx))
			assert.Equal(t, n.Repository.HTMLURL(ctx), n.HTMLURL(ctx))
		}
	})

	t.Run("StockIssueNotificationsLeaveThemAlone", func(t *testing.T) {
		require.NoError(t, activities_model.SetIssueReadBy(ctx, issueID, 2))
		require.NoError(t, activities_model.CreateOrUpdateIssueNotifications(ctx, issueID, commentID, 1, 5))
		for _, n := range []*activities_model.Notification{alert, sent} {
			got := unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{ID: n.ID})
			assert.Equal(t, activities_model.NotificationStatusUnread, got.Status)
			assert.Equal(t, n.CommentID, got.CommentID)
		}
		unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{UserID: 5, IssueID: issueID, Source: activities_model.NotificationSourceIssue})
	})

	t.Run("OutcomeComesBack", func(t *testing.T) {
		for _, tc := range []struct {
			from, want activities_model.NotificationStatus
		}{
			{activities_model.NotificationStatusRead, activities_model.NotificationStatusUnread},
			{activities_model.NotificationStatusUnread, activities_model.NotificationStatusUnread},
			{activities_model.NotificationStatusPinned, activities_model.NotificationStatusPinned},
		} {
			setRow(t, sent.ID, tc.from)
			require.NoError(t, activities_model.SaveModerationOutcomes(ctx, outcome))
			got := unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{ID: sent.ID})
			assert.Equal(t, tc.want, got.Status)
			assert.Greater(t, int64(got.UpdatedUnix), int64(1000), "it moves to the top")
			assert.Equal(t, 1, unittest.GetCount(t, &activities_model.Notification{Source: activities_model.NotificationSourceModerationOutcome}))
		}
	})

	t.Run("MarkAlertsRead", func(t *testing.T) {
		require.NoError(t, activities_model.CreateModerationAlerts(ctx, []int64{2, 4}, repoID, issueID, commentID+1))
		first := func() activities_model.NotificationStatus {
			return unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{ID: alert.ID}).Status
		}
		second := func(userID int64) activities_model.NotificationStatus {
			return load(t, activities_model.NotificationSourceModeration, userID).Status
		}
		const read, unread = activities_model.NotificationStatusRead, activities_model.NotificationStatusUnread
		assert.Equal(t, unread, first(), "a new alert leaves the older one")
		require.NoError(t, activities_model.MarkDecisionAlertsRead(ctx, issueID, []int64{commentID}))
		assert.Equal(t, []activities_model.NotificationStatus{read, unread, unread}, []activities_model.NotificationStatus{first(), second(2), second(4)})
		require.NoError(t, activities_model.MarkModerationAlertsRead(ctx, issueID, []int64{2}))
		assert.Equal(t, []activities_model.NotificationStatus{read, unread}, []activities_model.NotificationStatus{second(2), second(4)})
	})

	t.Run("Open", func(t *testing.T) {
		_, err := activities_model.OpenModerationNotification(ctx, sent.ID, 2)
		assert.True(t, db.IsErrNotExist(err), "another user's")
		_, err = activities_model.OpenModerationNotification(ctx, 4, 2)
		assert.True(t, db.IsErrNotExist(err), "not a moderation row")
		for _, tc := range []struct {
			from, want activities_model.NotificationStatus
		}{
			{activities_model.NotificationStatusUnread, activities_model.NotificationStatusRead},
			{activities_model.NotificationStatusPinned, activities_model.NotificationStatusPinned},
		} {
			setRow(t, sent.ID, tc.from)
			n, err := activities_model.OpenModerationNotification(ctx, sent.ID, 5)
			require.NoError(t, err)
			assert.NotNil(t, n.Repository)
			assert.Equal(t, tc.want, unittest.AssertExistsAndLoadBean(t, &activities_model.Notification{ID: sent.ID}).Status)
		}
	})
}
