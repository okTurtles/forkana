// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	auth_model "code.gitea.io/gitea/models/auth"
	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/json"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/setting"
	api "code.gitea.io/gitea/modules/structs"
	"code.gitea.io/gitea/modules/test"
	moderation_service "code.gitea.io/gitea/services/moderation"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModerationOwnerSources follows a Request sources case from the owner's side: who the
// article page tells, and every way a change to the section brings the case back.
func TestModerationOwnerSources(t *testing.T) {
	onGiteaRun(t, testModerationOwnerSources)
}

func testModerationOwnerSources(t *testing.T, u *url.URL) {
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()
	ctx := t.Context()
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(ctx))
	require.NoError(t, article.LoadSubject(ctx))
	_, err := moderation_service.EnsureSetup(ctx, moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)

	const early, career = "user-content-early-life", "user-content-career"
	content := "Intro.\n\n## Early life\n\nBorn in 1900.\n\n## Career\n\nWorked at NASA.\n"
	ownerSession := loginUser(t, article.Owner.Name)
	adminSession := loginUser(t, admin.Name)
	testEditFile(t, ownerSession, "user2", "repo1", "master", "README.md", content)

	// report files a report on the whole article, on a section, or on the block of it with the quote
	report := func(t *testing.T, section, quote string, reason moderation_model.Reason) *issues_model.Issue {
		t.Helper()
		sha, _, err := moderation_service.ArticleFormParts(ctx, article, "")
		require.NoError(t, err)
		in := moderation_service.ReportInput{
			Reporter: reader, Repo: article, ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorWhole,
			Reasons: []moderation_service.ReasonInput{{Reason: reason, Explanation: "Explained."}},
		}
		if section != "" {
			in.Anchor, in.CommitSHA, in.Section = moderation_model.AnchorSection, sha, section
		}
		for _, b := range markdown.SourceBlocks(ctx, []byte(content)) {
			if quote != "" && b.Quote == quote {
				in.Anchor, in.SourceStart, in.SourceEnd = moderation_model.AnchorExact, b.Start, b.End
			}
		}
		_, err = moderation_service.SubmitReport(ctx, in)
		require.NoError(t, err)
		c, err := moderation_model.FindOpenCase(ctx, article.ID, section, reason)
		require.NoError(t, err)
		require.NotNil(t, c)
		_, err = moderation_service.AssignToMe(ctx, admin, c.IssueID)
		require.NoError(t, err)
		return unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
	}
	requestSources := func(t *testing.T, issue *issues_model.Issue, passages ...int64) {
		t.Helper()
		_, err := moderation_service.ApplyDecision(ctx, admin, issue.ID, moderation_service.DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "When was it?", Passages: passages})
		require.NoError(t, err)
	}
	attention := func(t *testing.T, issue *issues_model.Issue) string {
		t.Helper()
		c, err := moderation_model.GetCase(ctx, issue.ID)
		require.NoError(t, err)
		return c.Attention
	}
	post := func(t *testing.T, s *TestSession, issue *issues_model.Issue, action string, fields map[string]string, status int) string {
		t.Helper()
		values := map[string]string{"_csrf": GetUserCSRFToken(t, s)}
		maps.Copy(values, fields)
		resp := s.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/%s", issue.Index, action), values), status)
		answer := new(decideAnswer)
		if status == http.StatusOK || status == http.StatusConflict || status == http.StatusUnprocessableEntity {
			DecodeJSON(t, resp, answer)
		}
		return answer.Code
	}

	issue := report(t, early, "Born in 1900.", moderation_model.ReasonNoSource)
	subs, err := moderation_model.FindSubmissionsByCase(ctx, issue.ID)
	require.NoError(t, err)
	require.Len(t, subs, 1)
	require.Equal(t, moderation_model.AnchorExact, subs[0].AnchorStatus)
	assert.Equal(t, "not_requested", post(t, adminSession, issue, "keep-waiting", nil, http.StatusConflict))
	articleURL := fmt.Sprintf("/subject/%s/%s", article.SubjectRelation.Slug, article.Owner.Name)
	page := func(t *testing.T, s *TestSession, query string) string {
		t.Helper()
		req := NewRequest(t, "GET", articleURL+query)
		if s == nil {
			return MakeRequest(t, req, http.StatusOK).Body.String()
		}
		return s.MakeRequest(t, req, http.StatusOK).Body.String()
	}
	const mark = "data-source-range"
	assert.NotContains(t, page(t, ownerSession, ""), mark, "nothing is requested yet")
	requestSources(t, issue, subs[0].ID)

	t.Run("WhoIsTold", func(t *testing.T) {
		body := page(t, ownerSession, "")
		assert.Contains(t, body, mark)
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		requests, err := moderation_service.FindOwnerSourceRequests(ctx, article, gitRepo, []byte(content))
		require.NoError(t, err)
		passage := requests.Requests[0].Passages[0]
		assert.Equal(t, "Born in 1900.", passage.Quote)
		require.NotEmpty(t, passage.Range)
		assert.Contains(t, body, `data-source-range="`+passage.Range+`"`, "the page has the block the data names")
		encoded, err := json.Marshal(requests)
		require.NoError(t, err)
		for _, secret := range []string{reader.Name, admin.Name, "Explained.", moderation_service.CaseLink(issue.Index)} {
			assert.NotContains(t, string(encoded), secret)
		}
		// for when the page's markup shows the requests
		assert.NotContains(t, body, moderation_service.CaseLink(issue.Index))
		assert.NotContains(t, body, "Explained.")
		page(t, ownerSession, "?mode=edit")

		readerSession := loginUser(t, reader.Name)
		assert.NotContains(t, page(t, readerSession, ""), mark, "a reader")
		assert.NotContains(t, page(t, nil, ""), mark, "signed out")
		assert.NotContains(t, page(t, adminSession, ""), mark, "a moderator uses the case page")
		commit, _, err := moderation_service.ArticleFormParts(ctx, article, "")
		require.NoError(t, err)
		assert.NotContains(t, page(t, ownerSession, "?version="+commit), mark, "a version of the article")

		row := &repo_model.ArticleCollaborator{RepoID: article.ID, UserID: reader.ID, InviterID: article.OwnerID, Role: repo_model.ArticleCollaboratorRoleMaintainer, Status: repo_model.ArticleCollaboratorStatusPending}
		require.NoError(t, db.Insert(ctx, row))
		assert.NotContains(t, page(t, readerSession, ""), mark, "an invitation not accepted yet")
		_, err = db.Exec(ctx, "UPDATE article_collaborator SET status = ? WHERE id = ?", repo_model.ArticleCollaboratorStatusAccepted, row.ID)
		require.NoError(t, err)
		assert.Contains(t, page(t, readerSession, ""), mark, "a maintainer")
		_, err = db.DeleteByID[repo_model.ArticleCollaborator](ctx, row.ID)
		require.NoError(t, err)

		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		assert.NotContains(t, page(t, ownerSession, ""), mark)
	})

	t.Run("Refusals", func(t *testing.T) {
		post(t, ownerSession, issue, "keep-waiting", nil, http.StatusNotFound)
		post(t, ownerSession, issue, "sourced", map[string]string{"passage": "0", "sourced": "true"}, http.StatusNotFound)
		post(t, adminSession, issue, "sourced", nil, http.StatusBadRequest)
		post(t, adminSession, issue, "sourced", map[string]string{"passage": "0"}, http.StatusBadRequest)
		assert.Equal(t, "bad_passages", post(t, adminSession, issue, "sourced", map[string]string{"passage": "99999", "sourced": "true"}, http.StatusUnprocessableEntity))
	})

	// Each edit brings the case back, and Keep waiting hands it to the owner again.
	keepWaiting := func(t *testing.T) {
		t.Helper()
		post(t, adminSession, issue, "keep-waiting", nil, http.StatusOK)
		require.Empty(t, attention(t, issue))
	}
	edited := func(year string) string { return strings.Replace(content, "1900", year, 1) }

	t.Run("WebEditor", func(t *testing.T) {
		testEditFile(t, ownerSession, "user2", "repo1", "master", "README.md", strings.Replace(content, "NASA", "ESA", 1))
		assert.Empty(t, attention(t, issue), "another section")
		testEditFile(t, ownerSession, "user2", "repo1", "master", "README.md", edited("1901"))
		assert.Equal(t, moderation_model.AttentionSourceAdded, attention(t, issue))
		keepWaiting(t)
	})

	t.Run("GitPush", func(t *testing.T) {
		dir := t.TempDir()
		remote := *u
		remote.Path = "user2/repo1.git"
		remote.User = url.UserPassword("user2", userPassword)
		doGitClone(dir, &remote)(t)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "README.md"), []byte(edited("1902")), 0o644))
		require.NoError(t, git.AddChanges(ctx, dir, true))
		signature := git.Signature{Name: "user2", Email: "user2@example.com", When: time.Now()}
		require.NoError(t, git.CommitChanges(ctx, dir, git.CommitChangesOptions{Committer: &signature, Author: &signature, Message: "edit"}))
		doGitPushTestRepository(dir, "origin", "master")(t)
		assert.Equal(t, moderation_model.AttentionSourceAdded, attention(t, issue))
		keepWaiting(t)
	})

	t.Run("MergedChangeRequest", func(t *testing.T) {
		testEditFileToNewBranch(t, ownerSession, "user2", "repo1", "master", "sources", "README.md", edited("1903"))
		assert.Empty(t, attention(t, issue), "not in the article yet")
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		sha, err := gitRepo.GetBranchCommitID("sources")
		require.NoError(t, err)
		_, err = moderation_service.SubmitReport(ctx, moderation_service.ReportInput{
			Reporter: reader, Repo: article, ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorSection, CommitSHA: sha, Section: career,
			Reasons: []moderation_service.ReasonInput{{Reason: moderation_model.ReasonNoSource, Explanation: "Explained."}},
		})
		require.ErrorIs(t, err, moderation_service.ErrInvalidReport, "a report can't quote a change request as the article")
		token := getTokenForLoggedInUser(t, ownerSession, auth_model.AccessTokenScopeWriteRepository)
		pr := new(api.PullRequest)
		DecodeJSON(t, ownerSession.MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/pulls",
			&api.CreatePullRequestOption{Head: "sources", Base: "master", Title: "Add a source"}).AddTokenAuth(token), http.StatusCreated), pr)
		merge := func() bool {
			resp := MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/user2/repo1/pulls/%d/merge", pr.Index),
				map[string]string{"Do": "merge"}).AddTokenAuth(token), NoExpectedStatus)
			return resp.Code == http.StatusOK
		}
		require.Eventually(t, merge, 10*time.Second, 200*time.Millisecond, "405 until its conflict check ends")
		assert.Equal(t, moderation_model.AttentionSourceAdded, attention(t, issue))
	})

	t.Run("RemoveSection", func(t *testing.T) {
		// The removal pushes while the decision holds the article's lock: with another request
		// open on the article, the push must neither wait for it nor count as a source.
		whole := report(t, "", "", moderation_model.ReasonNoSource)
		requestSources(t, whole)
		spam := report(t, career, "", moderation_model.ReasonOffTopicOrSpam)
		_, err := moderation_service.ApplyDecision(ctx, admin, spam.ID, moderation_service.DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Off topic.", RemoveScope: moderation_model.RemoveSection})
		require.NoError(t, err)
		assert.Empty(t, attention(t, whole))
	})

	t.Run("DeadlinePassed", func(t *testing.T) {
		keepWaiting(t)
		_, err := db.Exec(ctx, "UPDATE issue SET deadline_unix = 1000 WHERE id = ?", issue.ID)
		require.NoError(t, err)
		n, err := moderation_service.CheckDeadlines(ctx)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, moderation_model.AttentionDeadlinePassed, attention(t, issue))
		n, err = moderation_service.CheckDeadlines(ctx)
		require.NoError(t, err)
		assert.Zero(t, n)
		assert.Equal(t, "deadline_passed", post(t, adminSession, issue, "keep-waiting", nil, http.StatusConflict))
	})

	t.Run("Resolved", func(t *testing.T) {
		post(t, adminSession, issue, "sourced", map[string]string{"passage": strconv.FormatInt(subs[0].ID, 10), "sourced": "true"}, http.StatusOK)
		_, err := moderation_service.ApplyDecision(ctx, admin, issue.ID, moderation_service.DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Thanks."})
		require.NoError(t, err)
		c, err := moderation_model.GetCase(ctx, issue.ID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.ResolutionSourcesAdded, c.Resolution)
		assert.Equal(t, "closed", post(t, adminSession, issue, "keep-waiting", nil, http.StatusConflict))
	})
}
