// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package convert

import (
	"testing"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/unittest"
	api "code.gitea.io/gitea/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToNotificationThreadModeration(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	for name, tc := range map[string]struct {
		repoID, userID int64
		want           string // the subject's title
	}{
		"Public":       {repoID: 1, userID: 4, want: "user2/repo1"},
		"PrivateOwner": {repoID: 2, userID: 2, want: "user2/repo2"},
		"PrivateOther": {repoID: 2, userID: 4},
	} {
		t.Run(name, func(t *testing.T) {
			n := &activities_model.Notification{ID: 1, RepoID: tc.repoID, UserID: tc.userID, Source: activities_model.NotificationSourceModerationOutcome, IssueID: 1}
			require.NoError(t, n.LoadAttributes(t.Context()))
			thread := ToNotificationThread(t.Context(), n)
			assert.Equal(t, api.NotifySubjectRepository, thread.Subject.Type)
			assert.Equal(t, tc.want, thread.Subject.Title)
			assert.Equal(t, tc.want == "", thread.Repository == nil)
			assert.Equal(t, tc.want == "", thread.Subject.HTMLURL == "")
		})
	}
}
