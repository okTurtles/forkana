// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"testing"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	moderation_service "code.gitea.io/gitea/services/moderation"
	"code.gitea.io/gitea/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type decideAnswer struct {
	Case struct {
		Index int64  `json:"index"`
		Link  string `json:"link"`
	} `json:"case"`
	Closed       bool             `json:"closed"`
	ClosedCases  []map[string]any `json:"closed_cases"`
	Mine         int              `json:"mine"`
	RoomLeft     int              `json:"room_left"`
	Code         string           `json:"code"`
	ErrorMessage string           `json:"errorMessage"`
}

// TestModerationDecision is the decision endpoint over HTTP: access, a refusal of each
// kind and a decision that closes the case.
func TestModerationDecision(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}) // a site admin: a moderator
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(t.Context()))
	require.NoError(t, article.LoadSubject(t.Context()))
	_, err := moderation_service.EnsureSetup(t.Context(), moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)

	adminSession := loginUser(t, admin.Name)
	readerSession := loginUser(t, reader.Name)
	req := NewRequestWithJSON(t, "POST", fmt.Sprintf("/subject/%s/%s/-/report", article.SubjectRelation.Slug, article.Owner.Name), reportBody{
		ClientToken: uuid.NewString(), Anchor: "whole",
		Reasons: []reportReason{{"no-source", "Explained."}},
	})
	req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, readerSession))
	readerSession.MakeRequest(t, req, http.StatusOK)

	c, err := moderation_model.FindOpenCase(t.Context(), article.ID, moderation_model.SectionWholeArticle, moderation_model.ReasonNoSource)
	require.NoError(t, err)
	require.NotNil(t, c)
	caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
	decideURL := fmt.Sprintf("/-/moderation/cases/%d/decide", caseIssue.Index)

	post := func(t *testing.T, s *TestSession, fields map[string]string, status int) *decideAnswer {
		t.Helper()
		values := map[string]string{"_csrf": GetUserCSRFToken(t, s)}
		maps.Copy(values, fields)
		resp := s.MakeRequest(t, NewRequestWithValues(t, "POST", decideURL, values), status)
		answer := new(decideAnswer)
		if status != http.StatusNotFound {
			DecodeJSON(t, resp, answer)
		}
		return answer
	}
	resolved := map[string]string{"decision": "resolved", "owner_note": "Thanks for the source."}

	t.Run("Access", func(t *testing.T) {
		post(t, readerSession, resolved, http.StatusNotFound)
		// No CSRF token. A session of its own: the refusal clears the session's CSRF cookie.
		loginUser(t, admin.Name).MakeRequest(t, NewRequestWithValues(t, "POST", decideURL, resolved), http.StatusBadRequest)
		adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/moderation/cases/99999/decide",
			map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}), http.StatusNotFound)
		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		post(t, adminSession, resolved, http.StatusNotFound)
	})

	t.Run("NotYours", func(t *testing.T) {
		answer := post(t, adminSession, resolved, http.StatusConflict)
		assert.Equal(t, "not_yours", answer.Code)
		assert.Equal(t, "This case isn't assigned to you.", answer.ErrorMessage)
	})

	// Assign to me, then decide.
	adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/assign", caseIssue.Index),
		map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}), http.StatusOK)

	t.Run("Fields", func(t *testing.T) {
		answer := post(t, adminSession, map[string]string{"decision": "resolved"}, http.StatusUnprocessableEntity)
		assert.Equal(t, "owner_note_required", answer.Code)
		assert.Equal(t, "Write a note to the article's owner.", answer.ErrorMessage, "the locale's text")
		answer = post(t, adminSession, map[string]string{"decision": "dismissed", "owner_note": "Fine."}, http.StatusUnprocessableEntity)
		assert.Equal(t, "reporter_note_required", answer.Code)
		// a site admin can't escalate
		answer = post(t, adminSession, map[string]string{"decision": "escalated"}, http.StatusUnprocessableEntity)
		assert.Equal(t, "bad_decision", answer.Code)
		assert.Empty(t, decisionAudit(t, c.IssueID), "a refused decision writes nothing")
	})

	t.Run("RequestSources", func(t *testing.T) {
		postValues := func(t *testing.T, values url.Values, status int) *decideAnswer {
			t.Helper()
			values.Set("_csrf", GetUserCSRFToken(t, adminSession))
			values.Set("decision", "sources-requested")
			values.Set("owner_note", "Please add a source.")
			resp := adminSession.MakeRequest(t, NewRequestWithURLValues(t, "POST", decideURL, values), status)
			answer := new(decideAnswer)
			if status != http.StatusBadRequest {
				DecodeJSON(t, resp, answer)
			}
			return answer
		}
		postValues(t, url.Values{"passages": {"12", "x"}}, http.StatusBadRequest)
		answer := postValues(t, url.Values{"passages": {"99998", "99999"}}, http.StatusUnprocessableEntity)
		assert.Equal(t, "bad_passages", answer.Code, "repeated passages, none of this case")
		answer = postValues(t, url.Values{"deadline": {"2026-13-40"}}, http.StatusUnprocessableEntity)
		assert.Equal(t, "bad_deadline", answer.Code)
		assert.Equal(t, "Choose a deadline after today and at most 90 days away.", answer.ErrorMessage)
		assert.Empty(t, decisionAudit(t, c.IssueID))

		// a whole-article report: no passage to choose, the part is flagged; the default deadline
		answer = postValues(t, url.Values{}, http.StatusOK)
		assert.False(t, answer.Closed)
		assert.Equal(t, 1, answer.Mine)
		got, err := moderation_model.GetCase(t.Context(), c.IssueID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.WaitingOnOwner, got.WaitingOn)
		assert.NotZero(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID}).DeadlineUnix)

		answer = postValues(t, url.Values{}, http.StatusConflict)
		assert.Equal(t, "already_requested", answer.Code)
	})

	t.Run("Resolved", func(t *testing.T) {
		answer := post(t, adminSession, resolved, http.StatusOK)
		assert.Equal(t, caseIssue.Index, answer.Case.Index)
		assert.Equal(t, moderation_service.CaseLink(caseIssue.Index), answer.Case.Link)
		assert.True(t, answer.Closed)
		assert.NotNil(t, answer.ClosedCases, "an empty list, not null")
		assert.Empty(t, answer.ClosedCases)
		assert.Zero(t, answer.Mine)
		assert.Equal(t, setting.Moderation.MaxAssignedCases, answer.RoomLeft)
		require.Len(t, decisionAudit(t, c.IssueID), 2, "Request sources, then Resolved")
		got, err := moderation_model.GetCase(t.Context(), c.IssueID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.ResolutionSourcesAdded, got.Resolution)

		// the case page shows the decision in its timeline
		resp := adminSession.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/%s/%s/issues/%d", setting.Moderation.Org, setting.Moderation.Repo, caseIssue.Index)), http.StatusOK)
		assert.Contains(t, resp.Body.String(), "Thanks for the source.")

		answer = post(t, adminSession, resolved, http.StatusConflict)
		assert.Equal(t, "closed", answer.Code)
	})

	t.Run("RemoveSection", func(t *testing.T) {
		ctx := t.Context()
		sha, parts, err := moderation_service.ArticleFormParts(ctx, article, "")
		require.NoError(t, err)
		var section moderation_service.ArticlePart
		for _, p := range parts {
			if p.Kind == moderation_service.PartSection {
				section = p
				break
			}
		}
		require.NotEmpty(t, section.ID, "repository 1's README has a heading")
		_, err = moderation_service.SubmitReport(ctx, moderation_service.ReportInput{
			Reporter: reader, Repo: article, ClientToken: uuid.NewString(),
			Anchor: moderation_model.AnchorSection, CommitSHA: sha, Section: section.ID,
			Reasons: []moderation_service.ReasonInput{{Reason: moderation_model.ReasonOffTopicOrSpam, Explanation: "Off topic."}},
		})
		require.NoError(t, err)
		sc, err := moderation_model.FindOpenCase(ctx, article.ID, section.ID, moderation_model.ReasonOffTopicOrSpam)
		require.NoError(t, err)
		require.NotNil(t, sc)
		sectionIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: sc.IssueID})
		adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/assign", sectionIssue.Index),
			map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}), http.StatusOK)
		removeURL := fmt.Sprintf("/-/moderation/cases/%d/decide", sectionIssue.Index)
		decide := func(t *testing.T, fields map[string]string, status int) *decideAnswer {
			t.Helper()
			values := map[string]string{"_csrf": GetUserCSRFToken(t, adminSession), "decision": "removed", "owner_note": "Off topic."}
			maps.Copy(values, fields)
			answer := new(decideAnswer)
			DecodeJSON(t, adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", removeURL, values), status), answer)
			return answer
		}

		answer := decide(t, nil, http.StatusUnprocessableEntity)
		assert.Equal(t, "bad_scope", answer.Code)
		answer = decide(t, map[string]string{"remove_scope": "section", "owner_action": "suspend"}, http.StatusUnprocessableEntity)
		assert.Equal(t, "bad_owner_action", answer.Code)
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		before, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
		require.NoError(t, err)
		assert.Equal(t, sha, before, "a refused decision makes no commit")

		answer = decide(t, map[string]string{"remove_scope": "section"}, http.StatusOK)
		assert.True(t, answer.Closed)
		after, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
		require.NoError(t, err)
		assert.NotEqual(t, before, after, "the section was removed by a commit")
		_, parts, err = moderation_service.ArticleFormParts(ctx, article, "")
		require.NoError(t, err)
		for _, p := range parts {
			assert.NotEqual(t, section.ID, p.ID, "the section is gone")
		}

		// Decided again after a reopen: the section is already gone, so removing it is refused.
		for _, step := range []struct {
			action string
			fields map[string]string
		}{{"reopen", map[string]string{"reason": "Check again."}}, {"assign", nil}} {
			values := map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}
			maps.Copy(values, step.fields)
			adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/%s", sectionIssue.Index, step.action), values), http.StatusOK)
		}
		answer = decide(t, map[string]string{"remove_scope": "section"}, http.StatusConflict)
		assert.Equal(t, "section_gone", answer.Code)
		assert.Equal(t, "This section isn't in the article anymore. If the owner already removed it, choose Resolved. If its heading was renamed, use Change part.", answer.ErrorMessage)
	})
	t.Run("Reopen", func(t *testing.T) {
		reopenURL := fmt.Sprintf("/-/moderation/cases/%d/reopen", caseIssue.Index)
		reopen := func(t *testing.T, reason string, status int) map[string]any {
			t.Helper()
			resp := adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", reopenURL,
				map[string]string{"_csrf": GetUserCSRFToken(t, adminSession), "reason": reason}), status)
			answer := map[string]any{}
			DecodeJSON(t, resp, &answer)
			return answer
		}
		assert.Equal(t, "bad_reason", reopen(t, " ", http.StatusUnprocessableEntity)["code"])
		answer := reopen(t, "A reader found the source was copied.", http.StatusOK)
		assert.Equal(t, map[string]any{"index": float64(caseIssue.Index), "link": moderation_service.CaseLink(caseIssue.Index)}, answer["case"])
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID}).IsClosed)
		assert.Equal(t, "not_closed", reopen(t, "Again.", http.StatusConflict)["code"])
	})
}

func decisionAudit(t *testing.T, caseIssueID int64) []*moderation_model.Audit {
	t.Helper()
	entries, err := moderation_model.FindAuditByCase(t.Context(), caseIssueID)
	require.NoError(t, err)
	out := make([]*moderation_model.Audit, 0, len(entries))
	for _, e := range entries {
		if e.Action == moderation_model.AuditDecided || e.Action == moderation_model.AuditEscalated {
			out = append(out, e)
		}
	}
	return out
}
