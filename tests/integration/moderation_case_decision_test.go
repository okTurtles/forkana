// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	moderation_service "code.gitea.io/gitea/services/moderation"
	files_service "code.gitea.io/gitea/services/repository/files"
	"code.gitea.io/gitea/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModerationCaseDecisionPage is the case page's decision box over the #522 backend (#543):
// what Case.Decision offers (Choices, Passages, DefaultDeadline, CanRemoveSection, CanWarn), and
// what the page shows after Request sources, Remove with Warn and Reopen. The decisions' own
// rules are TestModerationDecision's.
func TestModerationCaseDecisionPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()
	ctx := t.Context()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}) // a site admin: a moderator
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(ctx))
	_, err := moderation_service.EnsureSetup(ctx, moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)

	gitRepo, err := gitrepo.OpenRepository(ctx, article)
	require.NoError(t, err)
	last, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
	gitRepo.Close()
	require.NoError(t, err)
	when := time.Now().Add(-time.Hour)
	resp, err := files_service.ChangeRepoFiles(ctx, article, article.Owner, &files_service.ChangeRepoFilesOptions{
		Files:        []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", FromTreePath: "README.md", ContentReader: strings.NewReader(caseReadme)}},
		Message:      "edit",
		OldBranch:    article.DefaultBranch,
		LastCommitID: last,
		Dates:        &files_service.CommitDateOptions{Author: when, Committer: when},
		InternalPush: true,
	})
	require.NoError(t, err)
	sha := resp.Commit.SHA

	// two exact passages of Career, and a section report on it
	var worked, retired markdown.SourceBlock
	for _, b := range markdown.SourceBlocks(ctx, []byte(caseReadme)) {
		switch b.Quote {
		case "Worked at NASA.":
			worked = b
		case "Retired.":
			retired = b
		}
	}
	exact := func(t *testing.T, reporter int64, b markdown.SourceBlock) {
		t.Helper()
		_, err := moderation_service.SubmitReport(ctx, moderation_service.ReportInput{
			Reporter: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: reporter}), Repo: article,
			ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorExact, CommitSHA: sha,
			SourceStart: b.Start, SourceEnd: b.End,
			Reasons: []moderation_service.ReasonInput{{Reason: moderation_model.ReasonNoSource, Explanation: "Which source?"}},
		})
		require.NoError(t, err)
	}
	exact(t, 5, worked)
	exact(t, 8, retired)
	c, err := moderation_model.FindOpenCase(ctx, article.ID, caseCareer, moderation_model.ReasonNoSource)
	require.NoError(t, err)
	require.NotNil(t, c)
	caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
	caseURL := fmt.Sprintf("/-/moderation/cases/%d", caseIssue.Index)
	session := loginUser(t, admin.Name)

	page := func(t *testing.T) *HTMLDoc {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", caseURL), http.StatusOK).Body)
	}
	post := func(t *testing.T, path string, values url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		values.Set("_csrf", GetUserCSRFToken(t, session))
		return session.MakeRequest(t, NewRequestWithURLValues(t, "POST", caseURL+path, values), status)
	}
	options := func(doc *HTMLDoc) []string {
		var out []string
		doc.Find(`#moderation-decision input[name="decision"]`).Each(func(_ int, s *goquery.Selection) {
			out = append(out, s.AttrOr("value", ""))
		})
		return out
	}

	t.Run("NotHolding", func(t *testing.T) {
		doc := page(t)
		assert.Zero(t, doc.Find("#moderation-decision").Length(), "only the holder decides")
		assert.Contains(t, doc.Find(".moderation-case-cannot-decide").Text(), "assign it to yourself")
	})

	t.Run("StaleUnassignMe", func(t *testing.T) {
		// another moderator holds the case: a stale "Unassign me" (POST /unassign) is refused,
		// and doesn't take the case from them
		_, _, err := issues_model.ToggleIssueAssignee(ctx, caseIssue, admin, 8)
		require.NoError(t, err)
		resp := post(t, "/unassign", url.Values{}, http.StatusConflict)
		assert.Contains(t, resp.Body.String(), `"code":"not_yours"`)
		ids, err := issues_model.GetAssigneeIDsByIssue(ctx, caseIssue.ID)
		require.NoError(t, err)
		assert.Equal(t, []int64{8}, ids, "still theirs")
		_, _, err = issues_model.ToggleIssueAssignee(ctx, caseIssue, admin, 8)
		require.NoError(t, err)
	})

	post(t, "/assign", url.Values{}, http.StatusOK)

	t.Run("Box", func(t *testing.T) {
		doc := page(t)
		// a site admin can't escalate: Choices in the contract's order, without escalated
		assert.Equal(t, []string{"dismissed", "resolved", "sources-requested", "removed"}, options(doc))
		passages := doc.Find(`input[name="passages"]`)
		assert.Equal(t, 2, passages.Length(), "both passages, ticked")
		assert.Equal(t, 2, doc.Find(`input[name="passages"][checked]`).Length())
		assert.Contains(t, doc.Find(".moderation-passages").Text(), "“Worked at NASA.”")
		// the deadline and the date picker's bounds: DefaultDeadline, MinDeadline and
		// MaxDeadline, in the server's time zone
		deadline := doc.Find(`input[name="deadline"]`)
		today := time.Now().In(setting.DefaultUILocation)
		assert.Equal(t, today.AddDate(0, 0, 14).Format(time.DateOnly), deadline.AttrOr("value", ""), "DefaultDeadline")
		assert.Equal(t, today.AddDate(0, 0, 1).Format(time.DateOnly), deadline.AttrOr("min", ""), "MinDeadline")
		assert.Equal(t, today.AddDate(0, 0, 90).Format(time.DateOnly), deadline.AttrOr("max", ""), "MaxDeadline")
		assert.Equal(t, "90", doc.Find("#moderation-decision").AttrOr("data-deadline-max-days", ""), "MaxDeadlineDays")
		assert.Equal(t, 1, doc.Find(`input[name="remove_scope"][value="section"]`).Length(), "CanRemoveSection")
		assert.Equal(t, 1, doc.Find(`input[name="owner_action"][value="warn"]`).Length(), "CanWarn: user2 is a person")
		assert.Zero(t, doc.Find(`input[name="owner_action"][checked]`).Length(), "nothing chosen for the moderator")
		assert.Zero(t, doc.Find(`[data-case-dialog="reopen"]`).Length(), "an open case")
		assert.Equal(t, 1, doc.Find(`.moderation-actions-menu [data-unassign-me][data-case-link$="`+caseURL+`"]`).Length(), "Unassign me posts /unassign")
	})

	t.Run("RequestSources", func(t *testing.T) {
		post(t, "/decide", url.Values{"decision": {"sources-requested"}, "owner_note": {"Please add a source."}, "passages": {firstPassageID(t, page(t))}}, http.StatusOK)
		doc := page(t)
		assert.Equal(t, []string{"dismissed", "resolved", "removed"}, options(doc), "sources are requested once")
		assert.Equal(t, 1, doc.Find(".moderation-case-banner-info").Length(), "waiting for sources")
		assert.Zero(t, doc.Find(".moderation-case-latest").Length(), "an open case waiting for the owner")
	})

	t.Run("RemoveWithWarn", func(t *testing.T) {
		post(t, "/decide", url.Values{"decision": {"removed"}, "remove_scope": {"section"}, "owner_action": {"warn"}, "owner_note": {"<b>Removed</b> for no source."}}, http.StatusOK)
		doc := page(t)
		assert.Zero(t, doc.Find("#moderation-decision").Length())
		assert.Equal(t, "Closed", strings.TrimSpace(doc.Find(".moderation-case-status .moderation-status-label").Text()))
		latest := doc.Find(".moderation-case-latest")
		assert.Equal(t, "removed", latest.AttrOr("data-decision", ""))
		assert.Contains(t, latest.Text(), "Latest decision")
		assert.Equal(t, "<b>Removed</b> for no source.", latest.Find(`[data-note="owner"]`).Text(), "plain text")
		assert.Zero(t, latest.Find("b").Length())
		reports := doc.Find(".moderation-case-report")
		require.Positive(t, reports.Length())
		reports.Each(func(_ int, s *goquery.Selection) {
			assert.Equal(t, "upheld", s.Find(".moderation-verdict").AttrOr("data-verdict", ""))
		})
		assert.Equal(t, 1, doc.Find(`[data-case-dialog="reopen"]`).Length(), "CanReopen")
		// the script checks the reason's 255 characters as the server counts them (trimmed, in
		// characters), so the textarea has no maxlength
		assert.Equal(t, 1, doc.Find(`#moderation-reopen-dialog textarea[name="reason"]:not([maxlength])`).Length())
	})

	t.Run("Reopen", func(t *testing.T) {
		post(t, "/reopen", url.Values{"reason": {"   "}}, http.StatusUnprocessableEntity)
		post(t, "/reopen", url.Values{"reason": {"Removed by mistake."}}, http.StatusOK)
		doc := page(t)
		assert.Contains(t, doc.Find(".moderation-case-banner-info").Text(), "Reopened: Removed by mistake.")
		latest := doc.Find(".moderation-case-latest")
		assert.Contains(t, latest.Text(), "Earlier decision", "the earlier decision stands until the next one")
		assert.Zero(t, doc.Find(`[data-case-dialog="reopen"]`).Length())
		assert.Zero(t, doc.Find("#moderation-decision").Length(), "back in the Queue, unassigned")
		post(t, "/reopen", url.Values{"reason": {"Again."}}, http.StatusConflict) // not_closed
	})
}

// firstPassageID returns the submission id of the first passage the decision box offers.
func firstPassageID(t *testing.T, doc *HTMLDoc) string {
	t.Helper()
	id := doc.Find(`input[name="passages"]`).First().AttrOr("value", "")
	require.NotEmpty(t, id)
	return id
}
