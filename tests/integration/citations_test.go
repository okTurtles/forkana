// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"strings"
	"testing"

	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	"code.gitea.io/gitea/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The endpoints of the article editor's link and cite tools (issue #399).
// Fixtures: user2's repo1 is the only article of the subject "example-subject".
func TestCitationEditorEndpoints(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	// the article lists and sections are the article editor's: signed-in users only (Pedro's
	// review of #561, point 3); user8 is a reader with no part in the fixture articles or orgs
	reader := loginUser(t, "user8")

	t.Run("SignInRequired", func(t *testing.T) {
		// a 401 the editor's tools can show, not a redirect to the login page that would set the
		// post-login redirect_to cookie to this JSON URL (review of 2026-12-14, #2)
		for _, path := range []string{"/explore/subjects/articles?detail=all&subject=example-subject", "/explore/subjects/headings?subject=example-subject&owner=user2"} {
			resp := MakeRequest(t, NewRequest(t, "GET", path), http.StatusUnauthorized)
			assert.Contains(t, resp.Body.String(), `"message"`, path)
			assert.NotContains(t, resp.Body.String(), "example-subject", path)
			for _, c := range resp.Result().Cookies() {
				assert.NotEqual(t, "redirect_to", c.Name, path)
			}
		}
	})

	t.Run("SuggestionDetails", func(t *testing.T) {
		resp := MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/suggestions?detail=1&q=example-subject"), http.StatusOK)
		var parsed struct {
			Subjects []string `json:"subjects"`
			Details  []struct {
				Name     string `json:"name"`
				Articles int64  `json:"articles"`
			} `json:"details"`
		}
		DecodeJSON(t, resp, &parsed)
		if assert.NotEmpty(t, parsed.Details) && assert.NotEmpty(t, parsed.Subjects) {
			assert.Equal(t, "example-subject", parsed.Details[0].Name)
			assert.EqualValues(t, 1, parsed.Details[0].Articles)
			assert.Equal(t, parsed.Subjects[0], parsed.Details[0].Name)
		}
	})

	t.Run("SubjectArticles", func(t *testing.T) {
		resp := reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?subject=example-subject"), http.StatusOK)
		var parsed struct {
			Subject  string `json:"subject"`
			Articles []struct {
				Owner string `json:"owner"`
			} `json:"articles"`
		}
		DecodeJSON(t, resp, &parsed)
		assert.Equal(t, "example-subject", parsed.Subject)
		if assert.Len(t, parsed.Articles, 1) {
			assert.Equal(t, "user2", parsed.Articles[0].Owner)
		}

		resp = reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?subject=no-such-subject"), http.StatusOK)
		assert.JSONEq(t, `{"subject":"","articles":[]}`, resp.Body.String())
		// an empty name is no subject (not the first subject of the table)
		resp = reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?subject="), http.StatusOK)
		assert.JSONEq(t, `{"subject":"","articles":[]}`, resp.Body.String())
	})

	t.Run("SubjectArticleDetails", func(t *testing.T) {
		// #158: when each article was updated and, with detail=1, how many sources it cites
		resp := reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?detail=1&subject=example-subject"), http.StatusOK)
		var parsed struct {
			Articles []struct {
				Owner   string `json:"owner"`
				Updated *int64 `json:"updated"`
				Sources *int   `json:"sources"`
			} `json:"articles"`
		}
		DecodeJSON(t, resp, &parsed)
		if assert.Len(t, parsed.Articles, 1) {
			assert.NotNil(t, parsed.Articles[0].Updated) // (0 in the fixtures)
			if assert.NotNil(t, parsed.Articles[0].Sources) {
				assert.Equal(t, 0, *parsed.Articles[0].Sources)
			}
		}
		// "See all" asks with detail=all, and gets the counts too (CI review #14)
		resp = reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?detail=all&subject=example-subject"), http.StatusOK)
		parsed.Articles = nil // the JSON decoder reuses list items: a stale count could pass
		DecodeJSON(t, resp, &parsed)
		if assert.Len(t, parsed.Articles, 1) {
			assert.NotNil(t, parsed.Articles[0].Sources)
		}
		// without detail, no git read and no count
		resp = reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?subject=example-subject"), http.StatusOK)
		parsed.Articles = nil
		DecodeJSON(t, resp, &parsed)
		if assert.Len(t, parsed.Articles, 1) {
			assert.Nil(t, parsed.Articles[0].Sources)
		}
	})

	t.Run("AnArticleMissingOnDiskLeavesItsCountOut", func(t *testing.T) {
		// review #3: one article that can't be read must not fail the list (the link card
		// would then call an existing subject missing). user30/repo50 has no git data.
		subject, err := repo_model.GetOrCreateSubject(t.Context(), "Missing on disk")
		require.NoError(t, err)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 50})
		repo.SubjectID = subject.ID
		require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(t.Context(), repo, "subject_id"))

		resp := reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?detail=1&subject=Missing+on+disk"), http.StatusOK)
		var parsed struct {
			Subject  string `json:"subject"`
			Articles []struct {
				Owner   string `json:"owner"`
				Sources *int   `json:"sources"`
			} `json:"articles"`
		}
		DecodeJSON(t, resp, &parsed)
		assert.Equal(t, "Missing on disk", parsed.Subject)
		if assert.Len(t, parsed.Articles, 1) {
			assert.Equal(t, "user30", parsed.Articles[0].Owner)
			assert.Nil(t, parsed.Articles[0].Sources)
		}
	})

	t.Run("SubjectHeadings", func(t *testing.T) {
		// #158: the sections of an article, for "[[Subject/Owner#"
		resp := reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/headings?subject=example-subject&owner=user2"), http.StatusOK)
		assert.JSONEq(t, `{"subject":"example-subject","owner":"user2","headings":[{"level":1,"text":"repo1","anchor":"repo1"}]}`, resp.Body.String())
		for _, q := range []string{"subject=example-subject&owner=user5", "subject=no-such-subject&owner=user2", "subject=example-subject"} {
			resp = reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/headings?"+q), http.StatusOK)
			assert.JSONEq(t, `{"subject":"","owner":"","headings":[]}`, resp.Body.String(), q)
		}
	})

	t.Run("PrivateOwnersAreHidden", func(t *testing.T) {
		// a public repository of a private organization is not listed, counted or linked
		subject, err := repo_model.GetOrCreateSubject(t.Context(), "Private org subject")
		require.NoError(t, err)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 40}) // privated_org, public
		repo.SubjectID = subject.ID
		require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(t.Context(), repo, "subject_id"))

		resp := reader.MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/articles?subject=Private+org+subject"), http.StatusOK)
		assert.JSONEq(t, `{"subject":"Private org subject","articles":[]}`, resp.Body.String())
		resp = MakeRequest(t, NewRequest(t, "GET", "/explore/subjects/suggestions?detail=1&q=Private+org+subject"), http.StatusOK)
		assert.Contains(t, resp.Body.String(), `{"name":"Private org subject","articles":0}`)

		// nor are its sections (review of 2026-12-14, #4)…
		const headings = "/explore/subjects/headings?subject=Private+org+subject&owner=privated_org"
		resp = reader.MakeRequest(t, NewRequest(t, "GET", headings), http.StatusOK)
		assert.JSONEq(t, `{"subject":"","owner":"","headings":[]}`, resp.Body.String())
		// …while a member of the organization gets them: the empty answer above is the
		// permission check, not a failure to read the article
		member := loginUser(t, "user5")
		resp = member.MakeRequest(t, NewRequest(t, "GET", headings), http.StatusOK)
		assert.JSONEq(t, `{"subject":"Private org subject","owner":"privated_org","headings":[{"level":1,"text":"repo40","anchor":"repo40"}]}`, resp.Body.String())
	})

	t.Run("LookupIsASignedInPost", func(t *testing.T) {
		// a GET (e.g. an <img> on another site) can't trigger a fetch
		MakeRequest(t, NewRequest(t, "GET", "/-/citation/lookup?q=10.1126/science.167.3918.449"), http.StatusMethodNotAllowed)
		session := loginUser(t, "user2")
		csrf := GetUserCSRFToken(t, session)
		// nor a POST without the CSRF token
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/citation/lookup", map[string]string{"q": "just words"}), http.StatusBadRequest)
		resp := session.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/citation/lookup", map[string]string{
			"_csrf": csrf,
			"q":     "just words",
		}), http.StatusBadRequest)
		assert.Contains(t, resp.Body.String(), "not a URL, DOI or ISBN")
	})

	t.Run("ArticleRendersLinksAndReferences", func(t *testing.T) {
		// the markdown preview renders the way an article does
		session := loginUser(t, "user2")
		req := NewRequestWithValues(t, "POST", "/-/markup", map[string]string{
			"_csrf":     GetUserCSRFToken(t, session),
			"mode":      "file",
			"context":   "/user2/repo1/src/branch/master",
			"file_path": "README.md",
			"text": "See [example-subject](subject/example-subject) and [Chang'e 4](subject/Chang'e 4).[^1]\n\n" +
				"[^1]: [\"Luna 2\"](https://nssdc.gsfc.nasa.gov/x). *NASA–NSSDC*.\n",
		})
		resp := session.MakeRequest(t, req, http.StatusOK)
		doc, err := goquery.NewDocumentFromReader(strings.NewReader(resp.Body.String()))
		assert.NoError(t, err)
		link := doc.Find("a.internal-link").First()
		assert.Equal(t, "example-subject", link.Text())
		assert.True(t, strings.HasSuffix(link.AttrOr("href", ""), "/subject/example-subject")) // the preview writes absolute links
		missing := doc.Find("a.internal-link-missing")
		assert.Equal(t, "Chang'e 4", missing.Text())
		assert.True(t, strings.HasSuffix(missing.AttrOr("href", ""), "/repo/create?subject=Chang%27e+4"))
		assert.Equal(t, "[1]", doc.Find("sup.footnote-ref").Text())
		assert.Equal(t, "References", doc.Find(".footnotes h2.footnotes-heading").Text())
		assert.Equal(t, 1, doc.Find(".footnotes a.external-link").Length())
	})
}
