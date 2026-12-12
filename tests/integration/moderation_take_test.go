// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"

	auth_model "code.gitea.io/gitea/models/auth"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/setting"
	api "code.gitea.io/gitea/modules/structs"
	"code.gitea.io/gitea/modules/test"
	moderation_service "code.gitea.io/gitea/services/moderation"
	"code.gitea.io/gitea/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// takeAnswer is the JSON of the take, assign and unassign endpoints, success or refusal.
type takeAnswer struct {
	Taken []struct {
		Index int64  `json:"index"`
		Link  string `json:"link"`
	} `json:"taken"`
	Mine         int    `json:"mine"`
	RoomLeft     int    `json:"room_left"`
	Code         string `json:"code"`
	ErrorMessage string `json:"errorMessage"`
}

// TestModerationTake checks the HTTP side of Take next, Assign to me and Unassign me. Their
// rules (order, limit, own cases, races) are tested in services/moderation's TestAssign.
func TestModerationTake(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()
	defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 10)()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(t.Context()))
	require.NoError(t, article.LoadSubject(t.Context()))
	reportURL := fmt.Sprintf("/subject/%s/%s/-/report", article.SubjectRelation.Slug, article.Owner.Name)

	_, err := moderation_service.EnsureSetup(t.Context(), moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)

	adminSession := loginUser(t, admin.Name) // a site admin is a moderator
	readerSession := loginUser(t, reader.Name)
	otherSession := loginUser(t, other.Name)

	for _, reason := range []string{"no-source", "doxxing"} {
		req := NewRequestWithJSON(t, "POST", reportURL, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{reason, "Explained."}},
		})
		req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, readerSession))
		readerSession.MakeRequest(t, req, http.StatusOK)
	}

	// The two cases by reason. Doxxing is harmful, so High: first by priority.
	caseIndex := map[moderation_model.Reason]int64{}
	view, err := moderation_service.Queue(t.Context(), admin, moderation_service.QueueOptions{})
	require.NoError(t, err)
	for _, row := range view.Rows {
		caseIndex[row.Reason] = row.Index
	}
	doxxing, noSource := caseIndex[moderation_model.ReasonDoxxing], caseIndex[moderation_model.ReasonNoSource]
	require.NotZero(t, doxxing)
	require.NotZero(t, noSource)

	post := func(t *testing.T, s *TestSession, url string, fields map[string]string, status int) *takeAnswer {
		t.Helper()
		values := map[string]string{"_csrf": GetUserCSRFToken(t, s)}
		for k, v := range fields {
			values[k] = v
		}
		resp := s.MakeRequest(t, NewRequestWithValues(t, "POST", url, values), status)
		answer := new(takeAnswer)
		if status != http.StatusNotFound {
			DecodeJSON(t, resp, answer)
		}
		return answer
	}

	t.Run("Access", func(t *testing.T) {
		post(t, otherSession, "/-/moderation/take", nil, http.StatusNotFound)
		post(t, otherSession, "/-/moderation/cases/1/assign", nil, http.StatusNotFound)
		// No CSRF token. A session of its own: the refusal clears the session's CSRF cookie.
		loginUser(t, admin.Name).MakeRequest(t, NewRequest(t, "POST", "/-/moderation/take"), http.StatusBadRequest)
		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		post(t, adminSession, "/-/moderation/take", nil, http.StatusNotFound)
	})

	t.Run("BadCount", func(t *testing.T) {
		answer := post(t, adminSession, "/-/moderation/take", map[string]string{"count": "abc"}, http.StatusUnprocessableEntity)
		assert.Equal(t, "bad_count", answer.Code)
		assert.Equal(t, "The number of cases to take must be a whole number above zero.", answer.ErrorMessage, "the locale's text")
	})

	t.Run("TakeNext", func(t *testing.T) {
		answer := post(t, adminSession, "/-/moderation/take", nil, http.StatusOK)
		require.Len(t, answer.Taken, 1)
		assert.Equal(t, doxxing, answer.Taken[0].Index, "the High case first")
		assert.Equal(t, fmt.Sprintf("%s/-/moderation/cases/%d", setting.AppSubURL, doxxing), answer.Taken[0].Link)
		assert.Equal(t, 1, answer.Mine)
		assert.Equal(t, 9, answer.RoomLeft)
	})

	t.Run("AssignToMe", func(t *testing.T) {
		second := noSource
		answer := post(t, adminSession, fmt.Sprintf("/-/moderation/cases/%d/assign", second), nil, http.StatusOK)
		require.Len(t, answer.Taken, 1)
		assert.Equal(t, second, answer.Taken[0].Index)
		assert.Equal(t, 2, answer.Mine)

		answer = post(t, adminSession, fmt.Sprintf("/-/moderation/cases/%d/assign", second), nil, http.StatusConflict)
		assert.Equal(t, "already_assigned", answer.Code)
		assert.Equal(t, "This case is already assigned.", answer.ErrorMessage)
		answer = post(t, adminSession, "/-/moderation/take", nil, http.StatusConflict)
		assert.Equal(t, "none_left", answer.Code)
		post(t, adminSession, "/-/moderation/cases/99999/assign", nil, http.StatusNotFound)
	})

	t.Run("UnassignMe", func(t *testing.T) {
		answer := post(t, adminSession, fmt.Sprintf("/-/moderation/cases/%d/unassign", noSource), nil, http.StatusOK)
		assert.Empty(t, answer.Taken)
		assert.NotNil(t, answer.Taken, "an empty list, not null")
		assert.Equal(t, 1, answer.Mine)
		answer = post(t, adminSession, fmt.Sprintf("/-/moderation/cases/%d/unassign", noSource), nil, http.StatusConflict)
		assert.Equal(t, "not_yours", answer.Code)
	})

	t.Run("StockAssigneeChangesRefused", func(t *testing.T) {
		// The issue sidebar and the API of the cases repository would skip the limit and the
		// timer: only the workspace changes a case's assignees.
		casesRepo, err := moderation_service.GetCasesRepo(t.Context())
		require.NoError(t, err)
		issue, err := issues_model.GetIssueByIndex(t.Context(), casesRepo.ID, noSource)
		require.NoError(t, err)
		casesPath := "/" + setting.Moderation.Org + "/" + setting.Moderation.Repo

		req := NewRequestWithValues(t, "POST", fmt.Sprintf("%s/issues/assignee?issue_ids=%d", casesPath, issue.ID), map[string]string{
			"_csrf": GetUserCSRFToken(t, adminSession), "id": strconv.FormatInt(admin.ID, 10), "action": "",
		})
		adminSession.MakeRequest(t, req, http.StatusForbidden)

		token := getTokenForLoggedInUser(t, adminSession, auth_model.AccessTokenScopeWriteIssue)
		req = NewRequestWithJSON(t, "PATCH", fmt.Sprintf("/api/v1/repos%s/issues/%d", casesPath, noSource), api.EditIssueOption{
			Assignees: []string{admin.Name},
		}).AddTokenAuth(token)
		MakeRequest(t, req, http.StatusForbidden)

		ids, err := issues_model.GetAssigneeIDsByIssue(t.Context(), issue.ID)
		require.NoError(t, err)
		assert.Empty(t, ids)
	})

	t.Run("AtLimit", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 1)()
		answer := post(t, adminSession, "/-/moderation/take", map[string]string{"count": "5"}, http.StatusConflict)
		assert.Equal(t, "at_limit", answer.Code)
		assert.Equal(t, "You hold the most cases you can (1). Close or unassign one to take another.", answer.ErrorMessage)
	})
}
