// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	auth_model "code.gitea.io/gitea/models/auth"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/setting"
	api "code.gitea.io/gitea/modules/structs"
	"code.gitea.io/gitea/modules/test"
	moderation_service "code.gitea.io/gitea/services/moderation"
	"code.gitea.io/gitea/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModerationQueue checks the queue page's HTTP side. Its data (order, counts, filters,
// search) is tested in services/moderation's TestQueue.
func TestModerationQueue(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(t.Context()))
	require.NoError(t, article.LoadSubject(t.Context()))
	reportURL := fmt.Sprintf("/subject/%s/%s/-/report", article.SubjectRelation.Slug, article.Owner.Name)

	_, err := moderation_service.EnsureSetup(t.Context(), moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)
	casesRepo, err := moderation_service.GetCasesRepo(t.Context())
	require.NoError(t, err)
	casesPath := "/" + setting.Moderation.Org + "/" + setting.Moderation.Repo

	adminSession := loginUser(t, admin.Name) // a site admin is a moderator
	readerSession := loginUser(t, reader.Name)
	otherSession := loginUser(t, other.Name)

	// An unusual word, only in a reporter's explanation.
	const word = "zanzibarquokka"
	report := func(t *testing.T, reason, explanation string) {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", reportURL, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{reason, explanation}},
		})
		req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, readerSession))
		readerSession.MakeRequest(t, req, http.StatusOK)
	}
	report(t, "no-source", "The claim about the "+word+" has no source.")
	report(t, "doxxing", "Shares a home address.") // harmful: High, so first by priority

	// rowReasons reads the reasons of the cases the queue page lists, in order.
	rowReasons := func(t *testing.T, query string) []string {
		t.Helper()
		doc := NewHTMLParser(t, adminSession.MakeRequest(t, NewRequest(t, "GET", "/-/moderation"+query), http.StatusOK).Body)
		var out []string
		doc.Find(".moderation-row").Each(func(_ int, el *goquery.Selection) {
			out = append(out, el.AttrOr("data-reason", ""))
		})
		return out
	}

	t.Run("Access", func(t *testing.T) {
		otherSession.MakeRequest(t, NewRequest(t, "GET", "/-/moderation"), http.StatusNotFound)
		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		adminSession.MakeRequest(t, NewRequest(t, "GET", "/-/moderation"), http.StatusNotFound)
	})

	t.Run("Parameters", func(t *testing.T) {
		assert.Equal(t, []string{"doxxing", "no-source"}, rowReasons(t, ""), "by priority")
		assert.Equal(t, []string{"no-source", "doxxing"}, rowReasons(t, "?sort=oldest"))
		assert.Empty(t, rowReasons(t, "?assignee=me"), "nothing is assigned to the admin")
		assert.Empty(t, rowReasons(t, "?state=closed"))
		assert.Equal(t, []string{"doxxing", "no-source"},
			rowReasons(t, "?tab=nope&state=nope&sort=nope&group=nope&assignee=nope&page=nope"), "unknown values are the defaults")
		assert.Equal(t, []string{"doxxing", "no-source"}, rowReasons(t, "?q="+url.QueryEscape(article.Name)))
		assert.Empty(t, rowReasons(t, "?q="+word), "explanations aren't searched")
	})

	t.Run("ExplanationsNotInIssueSearch", func(t *testing.T) {
		// The control: the issue indexer has the explanation, and a moderator finds it in the
		// cases repository's own issue list. The indexer updates in the background.
		require.Eventually(t, func() bool {
			resp := adminSession.MakeRequest(t, NewRequest(t, "GET", casesPath+"/issues?q="+word), http.StatusOK)
			return strings.Contains(resp.Body.String(), casesPath+"/issues/")
		}, 10*time.Second, 100*time.Millisecond, "the indexer never had the explanation")

		for name, s := range map[string]*TestSession{"Reporter": readerSession, "Other": otherSession} {
			t.Run(name, func(t *testing.T) {
				s.MakeRequest(t, NewRequest(t, "GET", casesPath+"/issues?q="+word), http.StatusNotFound)
				s.MakeRequest(t, NewRequest(t, "GET", casesPath+"/issues"), http.StatusNotFound)

				for _, page := range []string{
					"/issues?q=" + word,
					"/issues?type=created_by&q=" + word,
					"/issues?type=created_by",
					"/org/" + setting.Moderation.Org + "/issues?q=" + word,
				} {
					resp := s.MakeRequest(t, NewRequest(t, "GET", page), NoExpectedStatus)
					assert.NotContains(t, resp.Body.String(), casesPath+"/issues/", page)
				}

				var found []*api.Issue
				resp := s.MakeRequest(t, NewRequest(t, "GET", "/issues/search?q="+word), http.StatusOK)
				DecodeJSON(t, resp, &found)
				assert.Empty(t, found, "/issues/search")

				token := getTokenForLoggedInUser(t, s, auth_model.AccessTokenScopeReadIssue)
				for _, query := range []string{"?q=" + word, "?q=" + word + "&created=true", "?created=true&type=issues"} {
					resp = MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/issues/search"+query).AddTokenAuth(token), http.StatusOK)
					DecodeJSON(t, resp, &found)
					for _, issue := range found {
						assert.NotEqual(t, casesRepo.ID, issue.Repo.ID, query)
					}
					if strings.Contains(query, word) {
						assert.Empty(t, found, query)
					}
				}
			})
		}
	})

	// The row controls the take contract describes (queue_row.tmpl): Assign to me on an
	// unassigned case, unavailable at the limit; Unassign me (and "You ▾") on one's own.
	t.Run("Controls", func(t *testing.T) {
		page := func(t *testing.T) *HTMLDoc {
			t.Helper()
			return NewHTMLParser(t, adminSession.MakeRequest(t, NewRequest(t, "GET", "/-/moderation"), http.StatusOK).Body)
		}
		post := func(t *testing.T, url string) {
			t.Helper()
			adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", url, map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}), http.StatusOK)
		}
		row := func(doc *HTMLDoc, index string) *goquery.Selection {
			return doc.Find(`.moderation-row[data-index="` + index + `"]`)
		}

		doc := page(t)
		var indexes []string
		doc.Find(".moderation-row").Each(func(_ int, el *goquery.Selection) {
			indexes = append(indexes, el.AttrOr("data-index", ""))
		})
		require.Len(t, indexes, 2)
		for _, index := range indexes {
			assign := row(doc, index).Find(`.moderation-assign-button[data-queue-action$="/cases/` + index + `/assign"]`)
			assert.Equal(t, 1, assign.Length(), "Assign to me on case %s", index)
			assert.False(t, assign.Is("[disabled]"))
			assert.Equal(t, 0, row(doc, index).Find(".moderation-unassign-button").Length())
		}

		post(t, "/-/moderation/cases/"+indexes[0]+"/assign")
		defer post(t, "/-/moderation/cases/"+indexes[0]+"/unassign")
		doc = page(t)
		mine := row(doc, indexes[0])
		assert.Equal(t, 0, mine.Find(".moderation-assign-button").Length())
		// Unassign me posts /unassign, which refuses it once someone else holds the case
		assert.Equal(t, 1, mine.Find(`.moderation-unassign-button[data-unassign-me][data-case-link$="/cases/`+indexes[0]+`"]`).Length())
		assert.Equal(t, 1, mine.Find(".moderation-assignee-menu").Length())
		assert.Equal(t, 1, mine.Find(`.moderation-assignee-menu [data-assign-picker][data-case-link$="/cases/`+indexes[0]+`"]`).Length(), "Assign to… in You ▾")
		assert.Equal(t, 1, doc.Find("#moderation-assign-picker").Length())

		// at the limit: Assign to me and Take next case are unavailable, the banner shows
		defer test.MockVariableValue(&setting.Moderation.MaxAssignedCases, 1)()
		doc = page(t)
		assign := row(doc, indexes[1]).Find(".moderation-assign-button")
		assert.True(t, assign.Is("[disabled]"))
		assert.True(t, assign.HasClass("forkana-btn-unavailable"))
		assert.True(t, doc.Find(".moderation-take-button").Is("[disabled]"))
		// two copies (wider screen and phone); the copy reads the settings, never "10" or "48"
		banner := doc.Find(".moderation-limit-banner.moderation-wide-only")
		assert.Equal(t, 1, banner.Length())
		assert.Equal(t, 1, doc.Find(".moderation-limit-banner.moderation-phone-only").Length())
		assert.Equal(t, "You’ve reached your limit of 1 open case", strings.TrimSpace(banner.Find(".moderation-limit-banner-title").Text()))
		assert.Contains(t, banner.Find(".moderation-limit-banner-body").Text(), "for 48 hours")

		defer test.MockVariableValue(&setting.Moderation.AssignmentTimeout, 12*time.Hour)()
		banner = page(t).Find(".moderation-limit-banner.moderation-wide-only")
		assert.Contains(t, banner.Find(".moderation-limit-banner-body").Text(), "for 12 hours")
		defer test.MockVariableValue(&setting.Moderation.AssignmentTimeout, time.Hour)()
		banner = page(t).Find(".moderation-limit-banner.moderation-wide-only")
		assert.Contains(t, banner.Find(".moderation-limit-banner-body").Text(), "for 1 hour are")
	})
}
