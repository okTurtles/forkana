// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	routers_moderation "code.gitea.io/gitea/routers/web/moderation"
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

// TestModerationCase is the case page over a real article: the README is rewritten with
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

	// The commits are dated an hour either side of the reports, so that "as reported" for a
	// whole-article report (the last commit before it) doesn't depend on the clock's second.
	writeReadme := func(t *testing.T, content string, when time.Time) string {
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
			Dates:        &files_service.CommitDateOptions{Author: when, Committer: when},
			// no server runs the hooks in this test
			InternalPush: true,
		})
		require.NoError(t, err)
		return resp.Commit.SHA
	}
	reportedSHA := writeReadme(t, caseReadme, time.Now().Add(-time.Hour))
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
	// an exact passage on the reported revision, for the article's highlights; by another
	// reader, as user8's section report already covers it (the duplicate rule)
	var retired markdown.SourceBlock
	for _, b := range markdown.SourceBlocks(ctx, []byte(caseReadme)) {
		if b.Quote == "Retired." {
			retired = b
		}
	}
	require.NotZero(t, retired.End)
	retiredRange := fmt.Sprintf("%d-%d", retired.Start, retired.End)
	_, err = moderation_service.SubmitReport(ctx, moderation_service.ReportInput{
		Reporter: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 10}), Repo: article,
		ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorExact, CommitSHA: reportedSHA,
		SourceStart: retired.Start, SourceEnd: retired.End,
		Reasons: []moderation_service.ReasonInput{{Reason: moderation_model.ReasonNoSource, Explanation: "When?"}},
	})
	require.NoError(t, err)
	headSHA := writeReadme(t, caseReadmeEdited, time.Now().Add(time.Hour))

	career, err := moderation_model.FindOpenCase(ctx, article.ID, caseCareer, moderation_model.ReasonNoSource)
	require.NoError(t, err)
	require.NotNil(t, career)
	careerIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: career.IssueID})
	caseURL := fmt.Sprintf("/-/moderation/cases/%d", careerIssue.Index)
	adminSession := loginUser(t, admin.Name)

	t.Run("Page", func(t *testing.T) {
		doc := NewHTMLParser(t, adminSession.MakeRequest(t, NewRequest(t, "GET", caseURL), http.StatusOK).Body)
		reports := doc.Find(".moderation-case-reports")
		assert.Equal(t, "3", reports.AttrOr("data-reporters", ""))
		items := reports.Find("li.moderation-case-report")
		require.Equal(t, 3, items.Length(), "user5's and user8's section reports, user10's passage")
		assert.Equal(t, "user5", items.First().AttrOr("data-reporter", ""))
		explanation := items.First().Find(".moderation-case-reporter-explanation")
		assert.Equal(t, "No source for <b>NASA</b>.", explanation.Text(), "plain text: the tag is escaped, not rendered")
		assert.Zero(t, explanation.Find("b").Length())

		// as reported, with the README's line numbers: the heading without its marks, blank
		// lines left out
		var lines []string
		doc.Find(".moderation-case-section [data-line]").Each(func(_ int, s *goquery.Selection) {
			lines = append(lines, s.AttrOr("data-line", "")+":"+s.Text())
		})
		assert.Equal(t, []string{"7:Career", "9:Worked at NASA.", "11:Retired."}, lines)
		assert.True(t, doc.Find(`.moderation-case-section [data-line="7"]`).HasClass("heading"))

		// the changes, for the script to draw; the switcher (two open cases on the article);
		// Change part; no decision box for a moderator who doesn't hold the case
		assert.NotEmpty(t, doc.Find(".moderation-case-changes [data-case-hunks]").AttrOr("data-case-hunks", ""))
		assert.Contains(t, doc.Find(".moderation-switcher-menu > summary").Text(), "of 2 on this article")
		assert.Equal(t, 4, doc.Find(".moderation-part-menu [data-part-id]").Length(), "Introduction, Early life, Career, the whole article")
		assert.Zero(t, doc.Find("#moderation-decision").Length())
		assert.NotEmpty(t, doc.Find(".moderation-case-cannot-decide").Text())
	})

	// the unchanged "## Career" line of a change, marked as the parser reads it
	careerLine := moderation_service.DiffLine{Op: moderation_service.DiffEqual, Old: 7, New: 7, Text: "## Career", Heading: true, HeadingText: "Career"}

	t.Run("View", func(t *testing.T) {
		view, err := moderation_service.BuildCaseView(ctx, admin, careerIssue, career)
		require.NoError(t, err)
		require.NotNil(t, view.Section)
		assert.Equal(t, reportedSHA, view.Section.CommitSHA)
		assert.Equal(t, headSHA, view.Section.HeadSHA)
		assert.False(t, view.Section.Unchanged)
		require.Len(t, view.Section.Changes, 1)
		var changed []string
		for _, l := range view.Section.Changes[0].Lines {
			if l.Op != moderation_service.DiffEqual {
				changed = append(changed, l.Op+l.Text)
			}
		}
		assert.Equal(t, []string{"-Worked at NASA.", "+Worked at NASA from 1950."}, changed)
		assert.Contains(t, view.Section.Changes[0].Lines, careerLine)
		assert.Len(t, view.Switcher.Cases, 2, "the Career and Early life cases")
		var parts []string
		for _, p := range view.Parts {
			parts = append(parts, p.ID)
		}
		assert.Equal(t, []string{moderation_model.SectionIntro, caseEarlyLife, caseCareer, moderation_model.SectionWholeArticle}, parts)
	})

	t.Run("Article", func(t *testing.T) {
		get := func(t *testing.T, at string) *moderation_service.CaseArticle {
			t.Helper()
			resp := adminSession.MakeRequest(t, NewRequest(t, "GET", caseURL+"/article"+at), http.StatusOK)
			var out moderation_service.CaseArticle
			DecodeJSON(t, resp, &out)
			return &out
		}
		now := get(t, "")
		assert.Equal(t, headSHA, now.CommitSHA)
		assert.Contains(t, string(now.HTML), "from 1950")
		assert.Empty(t, now.Highlights, "the passage was reported on another revision")

		then := get(t, "?at=reported")
		assert.Equal(t, reportedSHA, then.CommitSHA)
		assert.NotContains(t, string(then.HTML), "from 1950")
		assert.Contains(t, string(then.HTML), `data-source-range="`+retiredRange+`"`)
		assert.Equal(t, []moderation_service.CaseHighlight{{Range: retiredRange, Reporter: "user10"}}, then.Highlights)

		// the article's owner, were they a moderator, would see the passage but not who quoted it
		asOwner, err := moderation_service.RenderCaseArticle(ctx, article.Owner, career, true)
		require.NoError(t, err)
		assert.Equal(t, []moderation_service.CaseHighlight{{Range: retiredRange}}, asOwner.Highlights)
	})

	t.Run("Compare", func(t *testing.T) {
		resp := adminSession.MakeRequest(t, NewRequest(t, "GET", caseURL+"/compare"), http.StatusOK)
		var out moderation_service.CaseCompare
		DecodeJSON(t, resp, &out)
		assert.Equal(t, reportedSHA, out.From)
		assert.Equal(t, headSHA, out.To)
		assert.False(t, out.Unavailable)
		require.Len(t, out.Hunks, 1, "one change")
		assert.Equal(t, 6, out.Hunks[0].OldStart, "three lines of context before line 9")
		assert.Contains(t, out.Hunks[0].Lines, careerLine)
	})

	t.Run("OnlyModerators", func(t *testing.T) {
		reader := loginUser(t, "user5")
		for _, path := range []string{"", "/article", "/compare"} {
			reader.MakeRequest(t, NewRequest(t, "GET", caseURL+path), http.StatusNotFound)
			adminSession.MakeRequest(t, NewRequest(t, "GET", "/-/moderation/cases/99999"+path), http.StatusNotFound)
		}
	})

	// After Page, View, Article and Compare, which count the article's two cases: it opens,
	// moves and merges others.
	t.Run("ChangePart", func(t *testing.T) {
		type refusal struct {
			Code string `json:"code"`
		}
		post := func(t *testing.T, s *TestSession, index int64, section string, status int) *httptest.ResponseRecorder {
			t.Helper()
			req := NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/part", index),
				map[string]string{"_csrf": GetUserCSRFToken(t, s), "section": section})
			return s.MakeRequest(t, req, status)
		}
		code := func(t *testing.T, resp *httptest.ResponseRecorder) string {
			t.Helper()
			var r refusal
			DecodeJSON(t, resp, &r)
			return r.Code
		}

		early, err := moderation_model.FindOpenCase(ctx, article.ID, caseEarlyLife, moderation_model.ReasonDoxxing)
		require.NoError(t, err)
		earlyIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: early.IssueID})
		require.NoError(t, moderation_model.ReturnToModerator(ctx, early.IssueID, moderation_model.AttentionNeedsReply, 0))

		assert.Equal(t, "bad_section", code(t, post(t, adminSession, earlyIssue.Index, "user-content-no-such-heading", http.StatusUnprocessableEntity)))

		// no doxxing case on Career: the case moves, and the moderator's action clears its attention
		var moved routers_moderation.ChangePartResponse
		DecodeJSON(t, post(t, adminSession, earlyIssue.Index, caseCareer, http.StatusOK), &moved)
		assert.False(t, moved.Merged)
		assert.Equal(t, earlyIssue.Index, moved.Case.Index)
		c, err := moderation_model.GetCase(ctx, early.IssueID)
		require.NoError(t, err)
		assert.Equal(t, caseCareer, c.SectionAnchor)
		assert.Equal(t, "Career", c.SectionTitle)
		assert.Empty(t, c.Attention)

		// a no-source case on the introduction merges into the Career one
		report(t, 9, moderation_model.SectionIntro, moderation_model.ReasonNoSource, "Unsourced intro.")
		intro, err := moderation_model.FindOpenCase(ctx, article.ID, moderation_model.SectionIntro, moderation_model.ReasonNoSource)
		require.NoError(t, err)
		require.NotNil(t, intro)
		introIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: intro.IssueID})
		var merged routers_moderation.ChangePartResponse
		DecodeJSON(t, post(t, adminSession, introIssue.Index, caseCareer, http.StatusOK), &merged)
		assert.True(t, merged.Merged)
		assert.Equal(t, careerIssue.Index, merged.Case.Index)
		assert.Equal(t, fmt.Sprintf("%s/-/moderation/cases/%d", setting.AppSubURL, careerIssue.Index), merged.Case.Link)
		assert.Equal(t, "closed", code(t, post(t, adminSession, introIssue.Index, moderation_model.SectionWholeArticle, http.StatusConflict)))

		// a case the moderator reported is theirs: another moderator changes its part
		report(t, 1, caseEarlyLife, moderation_model.ReasonGraphicViolence, "Gore.")
		own, err := moderation_model.FindOpenCase(ctx, article.ID, caseEarlyLife, moderation_model.ReasonGraphicViolence)
		require.NoError(t, err)
		ownIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: own.IssueID})
		assert.Equal(t, "cannot_act", code(t, post(t, adminSession, ownIssue.Index, caseCareer, http.StatusConflict)))

		post(t, loginUser(t, "user5"), ownIssue.Index, caseCareer, http.StatusNotFound)

		// without the CSRF token (a session of its own: the refusal drops the token's cookie)
		loginUser(t, admin.Name).MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/-/moderation/cases/%d/part", ownIssue.Index),
			map[string]string{"section": caseCareer}), http.StatusBadRequest)
	})

	t.Run("AssignTo", func(t *testing.T) {
		url := caseURL + "/assign-to"
		post := func(t *testing.T, s *TestSession, assignee string, status int) *httptest.ResponseRecorder {
			t.Helper()
			return s.MakeRequest(t, NewRequestWithValues(t, "POST", url,
				map[string]string{"_csrf": GetUserCSRFToken(t, s), "assignee": assignee}), status)
		}
		var given routers_moderation.AssignToResponse
		DecodeJSON(t, post(t, adminSession, "1", http.StatusOK), &given)
		require.NotNil(t, given.Assignee)
		assert.Equal(t, "user1", given.Assignee.Name)
		assert.Nil(t, given.PreviousAssignee)
		assert.Equal(t, 1, given.Mine)

		var back routers_moderation.AssignToResponse
		DecodeJSON(t, post(t, adminSession, "0", http.StatusOK), &back)
		assert.Nil(t, back.Assignee)
		require.NotNil(t, back.PreviousAssignee, "for Undo")
		assert.Equal(t, int64(1), back.PreviousAssignee.ID)

		resp := post(t, adminSession, "2", http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), `"code":"not_moderator"`, "user2 isn't a moderator")
		for _, bad := range []string{"abc", "-1", ""} {
			post(t, adminSession, bad, http.StatusBadRequest) // not a user id: a client's bug
		}
		post(t, loginUser(t, "user5"), "1", http.StatusNotFound)
		loginUser(t, admin.Name).MakeRequest(t, NewRequestWithValues(t, "POST", url, map[string]string{"assignee": "1"}), http.StatusBadRequest)
	})

	t.Run("Moderators", func(t *testing.T) {
		var list []routers_moderation.ModeratorEntry
		DecodeJSON(t, adminSession.MakeRequest(t, NewRequest(t, "GET", "/-/moderation/moderators"), http.StatusOK), &list)
		names := map[string]bool{}
		for _, m := range list {
			names[m.Name] = m.IsAdmin
		}
		assert.True(t, names["user1"], "the site admin, marked as one")
		assert.NotContains(t, names, "user2")
		loginUser(t, "user5").MakeRequest(t, NewRequest(t, "GET", "/-/moderation/moderators"), http.StatusNotFound)
	})

	t.Run("WholeArticleReport", func(t *testing.T) {
		// a whole-article report carries no commit: as reported is the article's last commit
		// before it, not the edit made since
		_, err := moderation_service.SubmitReport(ctx, moderation_service.ReportInput{
			Reporter: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 11}), Repo: article,
			ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorWhole,
			Reasons: []moderation_service.ReasonInput{{Reason: moderation_model.ReasonHateOrHarassment, Explanation: "Slurs."}},
		})
		require.NoError(t, err)
		whole, err := moderation_model.FindOpenCase(ctx, article.ID, moderation_model.SectionWholeArticle, moderation_model.ReasonHateOrHarassment)
		require.NoError(t, err)
		require.NotNil(t, whole)
		wholeIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: whole.IssueID})
		view, err := moderation_service.BuildCaseView(ctx, admin, wholeIssue, whole)
		require.NoError(t, err)
		require.NotNil(t, view.Section)
		assert.Equal(t, reportedSHA, view.Section.CommitSHA)
		assert.Equal(t, headSHA, view.Section.HeadSHA)
		assert.False(t, view.Section.Unchanged)

		wholeURL := fmt.Sprintf("/-/moderation/cases/%d", wholeIssue.Index)
		var cmp moderation_service.CaseCompare
		DecodeJSON(t, adminSession.MakeRequest(t, NewRequest(t, "GET", wholeURL+"/compare"), http.StatusOK), &cmp)
		assert.Equal(t, reportedSHA, cmp.From, "the page and the dialogs agree")

		// held, the whole-article case's box: nothing chosen, Apply unavailable, the whole
		// article as the only scope (no CanRemoveSection), no Suspend or Ban
		adminSession.MakeRequest(t, NewRequestWithValues(t, "POST", wholeURL+"/assign", map[string]string{"_csrf": GetUserCSRFToken(t, adminSession)}), http.StatusOK)
		doc := NewHTMLParser(t, adminSession.MakeRequest(t, NewRequest(t, "GET", wholeURL), http.StatusOK).Body)
		assert.Equal(t, 4, doc.Find(`#moderation-decision input[name="decision"]`).Length(), "a site admin: no Escalate")
		assert.Zero(t, doc.Find(`#moderation-decision input[name="decision"][checked]`).Length())
		_, disabled := doc.Find(".moderation-apply").Attr("disabled")
		assert.True(t, disabled)
		assert.Zero(t, doc.Find(`input[name="remove_scope"][value="section"]`).Length())
		assert.Equal(t, 1, doc.Find(`input[type="hidden"][name="remove_scope"][value="article"]`).Length())
		assert.Zero(t, doc.Find(`input[name="owner_action"][value="suspend"], input[name="owner_action"][value="ban"]`).Length(), "no Suspend or Ban in Story 1")
		assert.Zero(t, doc.Find(`input[name="passages"]`).Length(), "a whole-article report: no passage list")

		t.Run("ReportedMissing", func(t *testing.T) {
			// the reported revision is gone (rewritten history): the page still opens
			_, err := db.GetEngine(ctx).Exec("UPDATE moderation_submission SET commit_sha = ? WHERE id IN (SELECT submission_id FROM moderation_report WHERE case_issue_id = ?)",
				strings.Repeat("0", 40), whole.IssueID)
			require.NoError(t, err)
			view, err := moderation_service.BuildCaseView(ctx, admin, wholeIssue, whole)
			require.NoError(t, err)
			assert.True(t, view.ReportedMissing)
			assert.Nil(t, view.Section)
			assert.NotEmpty(t, view.Parts, "Change part still works")

			adminSession.MakeRequest(t, NewRequest(t, "GET", wholeURL), http.StatusOK)
			adminSession.MakeRequest(t, NewRequest(t, "GET", wholeURL+"/article?at=reported"), http.StatusNotFound)
			var cmp moderation_service.CaseCompare
			DecodeJSON(t, adminSession.MakeRequest(t, NewRequest(t, "GET", wholeURL+"/compare"), http.StatusOK), &cmp)
			assert.True(t, cmp.Unavailable)
		})

		t.Run("ClosedWithoutDecision", func(t *testing.T) {
			// a case closed with no decision (no decider): the page says Closed, with no
			// decision box (#543)
			// (straight in the database: the case issue depends on its reason issues)
			_, err := db.GetEngine(ctx).Exec("UPDATE issue SET is_closed = ?, closed_unix = ? WHERE id = ?", true, time.Now().Unix(), whole.IssueID)
			require.NoError(t, err)
			doc := NewHTMLParser(t, adminSession.MakeRequest(t, NewRequest(t, "GET", wholeURL), http.StatusOK).Body)
			assert.Contains(t, doc.Find(".moderation-case-banner-closed").Text(), "Closed")
			assert.Equal(t, "Closed", strings.TrimSpace(doc.Find(".moderation-case-status .moderation-status-label").Text()))
			assert.Zero(t, doc.Find("#moderation-decision").Length())
		})
	})
}
