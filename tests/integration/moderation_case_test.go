// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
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
	files_service "code.gitea.io/gitea/services/repository/files"
	"code.gitea.io/gitea/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	caseReadme       = "Intro text.\n\n## Early life\n\nBorn in 1900.\n\n## Career\n\nWorked at NASA.\n\nRetired.\n"
	caseReadmeEdited = "Intro text.\n\n## Early life\n\nBorn in 1900.\n\n## Career\n\nWorked at NASA from 1950.\n\nRetired.\n"
	caseCareer       = "user-content-career"
	caseEarlyLife    = "user-content-early-life"
)

// TestModerationCase is the case page (#521) over a real article: the README is rewritten with
// two sections, reported, then edited, so the page has something to compare.
func TestModerationCase(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()
	ctx := t.Context()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}) // a site admin: a moderator
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(ctx))
	_, err := moderation_service.EnsureSetup(ctx, moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)

	writeReadme := func(t *testing.T, content string) string {
		t.Helper()
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		last, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
		require.NoError(t, err)
		resp, err := files_service.ChangeRepoFiles(ctx, article, article.Owner, &files_service.ChangeRepoFilesOptions{
			Files:        []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", FromTreePath: "README.md", ContentReader: strings.NewReader(content)}},
			Message:      "edit",
			OldBranch:    article.DefaultBranch,
			LastCommitID: last,
			// no server runs the hooks in this test
			InternalPush: true,
		})
		require.NoError(t, err)
		return resp.Commit.SHA
	}
	reportedSHA := writeReadme(t, caseReadme)
	report := func(t *testing.T, reporterID int64, section string, reason moderation_model.Reason, explanation string) {
		t.Helper()
		_, err := moderation_service.SubmitReport(ctx, moderation_service.ReportInput{
			Reporter:    unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: reporterID}),
			Repo:        article,
			ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorSection, CommitSHA: reportedSHA, Section: section,
			Reasons: []moderation_service.ReasonInput{{Reason: reason, Explanation: explanation}},
		})
		require.NoError(t, err)
	}
	report(t, 5, caseCareer, moderation_model.ReasonNoSource, "No source for <b>NASA</b>.")
	report(t, 8, caseCareer, moderation_model.ReasonNoSource, "Unsourced.")
	report(t, 5, caseEarlyLife, moderation_model.ReasonDoxxing, "A birth date.")
	writeReadme(t, caseReadmeEdited)

	career, err := moderation_model.FindOpenCase(ctx, article.ID, caseCareer, moderation_model.ReasonNoSource)
	require.NoError(t, err)
	require.NotNil(t, career)
	careerIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: career.IssueID})
	caseURL := fmt.Sprintf("/-/moderation/cases/%d", careerIssue.Index)
	adminSession := loginUser(t, admin.Name)

	t.Run("Page", func(t *testing.T) {
		doc := NewHTMLParser(t, adminSession.MakeRequest(t, NewRequest(t, "GET", caseURL), http.StatusOK).Body)
		reports := doc.Find(".moderation-case-reports")
		assert.Equal(t, "2", reports.AttrOr("data-reporters", ""))
		items := reports.Find("li")
		require.Equal(t, 2, items.Length())
		assert.Equal(t, "user5", items.First().AttrOr("data-reporter", ""))
		assert.Equal(t, "No source for <b>NASA</b>.", items.First().Text(), "plain text: the tag is escaped, not rendered")
		assert.Zero(t, items.Find("b").Length())

		var lines []string
		doc.Find(".moderation-case-section [data-line]").Each(func(_ int, s *goquery.Selection) {
			lines = append(lines, s.AttrOr("data-line", "")+":"+s.Text())
		})
		assert.Equal(t, []string{"7:## Career", "8:", "9:Worked at NASA.", "10:", "11:Retired."}, lines, "as reported, with the README's line numbers")
	})

	t.Run("View", func(t *testing.T) {
		view, err := moderation_service.BuildCaseView(ctx, admin, careerIssue, career)
		require.NoError(t, err)
		require.NotNil(t, view.Section)
		assert.Equal(t, reportedSHA, view.Section.CommitSHA)
		assert.NotEqual(t, reportedSHA, view.Section.HeadSHA)
		assert.False(t, view.Section.Unchanged)
		require.Len(t, view.Section.Changes, 1)
		var changed []string
		for _, l := range view.Section.Changes[0].Lines {
			if l.Op != moderation_service.DiffEqual {
				changed = append(changed, l.Op+l.Text)
			}
		}
		assert.Equal(t, []string{"-Worked at NASA.", "+Worked at NASA from 1950."}, changed)
		assert.Len(t, view.Switcher.Cases, 2, "the Career and Early life cases")
		var parts []string
		for _, p := range view.Parts {
			parts = append(parts, p.ID)
		}
		assert.Equal(t, []string{moderation_model.SectionIntro, caseEarlyLife, caseCareer, moderation_model.SectionWholeArticle}, parts)
	})
}
