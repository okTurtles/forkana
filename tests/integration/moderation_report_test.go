// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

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
	"code.gitea.io/gitea/modules/timeutil"
	routers_moderation "code.gitea.io/gitea/routers/web/moderation"
	moderation_service "code.gitea.io/gitea/services/moderation"
	files_service "code.gitea.io/gitea/services/repository/files"
	"code.gitea.io/gitea/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reportReason struct {
	Reason      string `json:"reason"`
	Explanation string `json:"explanation"`
}

type reportBody struct {
	ClientToken string         `json:"client_token"`
	Anchor      string         `json:"anchor"`
	CommitSHA   string         `json:"commit_sha,omitempty"`
	Range       string         `json:"range,omitempty"`
	Quote       string         `json:"quote,omitempty"`
	Section     string         `json:"section,omitempty"`
	Reasons     []reportReason `json:"reasons"`
}

func TestModerationReport(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2's article on example-subject
	require.NoError(t, article.LoadOwner(t.Context()))
	require.NoError(t, article.LoadSubject(t.Context()))
	reportURL := fmt.Sprintf("/subject/%s/%s/-/report", article.SubjectRelation.Slug, article.Owner.Name)

	_, err := moderation_service.EnsureSetup(t.Context(), moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)
	casesRepo, err := moderation_service.GetCasesRepo(t.Context())
	require.NoError(t, err)

	gitRepo, err := gitrepo.OpenRepository(t.Context(), article)
	require.NoError(t, err)
	defer gitRepo.Close()
	commitSHA, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
	require.NoError(t, err)
	commit, err := gitRepo.GetCommit(commitSHA)
	require.NoError(t, err)
	blob, err := commit.Tree.GetBlobByPath("README.md")
	require.NoError(t, err)
	readme, err := blob.GetBlobBytes(1 << 20)
	require.NoError(t, err)
	blocks := markdown.SourceBlocks(t.Context(), readme)
	require.NotEmpty(t, blocks)
	block := blocks[0]
	blockRange := fmt.Sprintf("%d-%d", block.Start, block.End)

	readerSession := loginUser(t, reader.Name)
	otherSession := loginUser(t, other.Name)
	post := func(t *testing.T, s *TestSession, body any, status int) *routers_moderation.ReportResponse {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", reportURL, body)
		req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, s))
		resp := s.MakeRequest(t, req, status)
		if status != http.StatusOK {
			return nil
		}
		var out routers_moderation.ReportResponse
		DecodeJSON(t, resp, &out)
		return &out
	}
	// the part an exact report on block files under
	blockSection := block.SectionAnchor
	if blockSection == "" {
		blockSection = moderation_model.SectionIntro
	}
	openCase := func(t *testing.T, section string, reason moderation_model.Reason) *moderation_model.Case {
		t.Helper()
		c, err := moderation_model.FindOpenCase(t.Context(), article.ID, section, reason)
		require.NoError(t, err)
		return c
	}
	countIssues := func(t *testing.T) int {
		t.Helper()
		return unittest.GetCount(t, &issues_model.Issue{RepoID: casesRepo.ID})
	}

	t.Run("OffIs404", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
		req := NewRequestWithJSON(t, "POST", reportURL, reportBody{})
		req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, readerSession))
		readerSession.MakeRequest(t, req, http.StatusNotFound)
	})

	t.Run("SignedOutIsRefused", func(t *testing.T) {
		// a signed-out POST has no CSRF token, and is refused before it reaches the sign-in check
		MakeRequest(t, NewRequestWithJSON(t, "POST", reportURL, reportBody{}), http.StatusBadRequest)
	})

	token := uuid.NewString()
	t.Run("FilesOneCasePerReason", func(t *testing.T) {
		out := post(t, readerSession, reportBody{
			ClientToken: token, Anchor: "exact", CommitSHA: commitSHA, Range: blockRange,
			Reasons: []reportReason{{"doxxing", "Shares a home address."}, {"no-source", "No source for the claim."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		assert.Equal(t, []string{"doxxing", "no-source"}, out.Filed)
		assert.Equal(t, 4, countIssues(t), "two cases and two reason issues")

		sub, err := moderation_model.GetSubmission(t.Context(), out.SubmissionID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.AnchorExact, sub.AnchorStatus)
		assert.Equal(t, article.ID, sub.TargetRepoID)
		assert.Equal(t, int64(block.Start), sub.SourceStart)
		assert.Equal(t, block.Quote, sub.Quote, "the quote comes from the server's parse")

		reports, err := moderation_model.FindReportsBySubmission(t.Context(), sub.ID)
		require.NoError(t, err)
		require.Len(t, reports, 2)
		for _, r := range reports {
			c := openCase(t, blockSection, r.Reason)
			require.NotNil(t, c, "a case for %s", r.Reason)
			assert.Equal(t, c.IssueID, r.CaseIssueID)
			assert.Equal(t, moderation_model.CaseKindArticle, c.Kind)
			assert.Equal(t, article.OwnerID, c.TargetUserID)

			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: r.IssueID})
			assert.Equal(t, reader.ID, issue.PosterID)
			require.NoError(t, issue.LoadLabels(t.Context()))
			assert.ElementsMatch(t, []string{"type/report", r.Reason.LabelName()}, labelNames(issue.Labels))
			unittest.AssertExistsAndLoadBean(t, &issues_model.IssueDependency{IssueID: c.IssueID, DependencyID: r.IssueID})

			caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
			require.NoError(t, caseIssue.LoadLabels(t.Context()))
			assert.ElementsMatch(t, []string{"type/case", "kind/article", "source/reader", r.Reason.LabelName()}, labelNames(caseIssue.Labels))
			wantPriority := moderation_service.PriorityNormal // no-source, with one report
			if r.Reason == moderation_model.ReasonDoxxing {
				wantPriority = moderation_service.PriorityHigh // a harmful reason
			}
			assert.Equal(t, wantPriority, caseIssue.Priority, r.Reason)
			assert.Contains(t, caseIssue.Title, string(r.Reason))

			audit, err := moderation_model.FindAuditByCase(t.Context(), c.IssueID)
			require.NoError(t, err)
			require.Len(t, audit, 1, "one entry per case")
			assert.Equal(t, moderation_model.AuditReportFiled, audit[0].Action)
			assert.Equal(t, moderation_model.ActorUser, audit[0].ActorRole)
			assert.Equal(t, r.Reason, audit[0].Reason)
			assert.Equal(t, string(r.Reason), audit[0].Summary)
			assert.NotContains(t, audit[0].Summary, "home address", "no typed text in the audit log")
		}
	})

	t.Run("CasePageHighlightsThePassage", func(t *testing.T) {
		caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: openCase(t, blockSection, moderation_model.ReasonDoxxing).IssueID})
		// the case page's "Show current article" (#543) renders the article as it was reported,
		// with the reported passage to highlight
		session := loginUser(t, admin.Name)
		session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/-/moderation/cases/%d", caseIssue.Index)), http.StatusOK)
		resp := session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/-/moderation/cases/%d/article?at=reported", caseIssue.Index)), http.StatusOK)
		var article moderation_service.CaseArticle
		DecodeJSON(t, resp, &article)
		require.Len(t, article.Highlights, 1)
		assert.Equal(t, blockRange, article.Highlights[0].Range)
		assert.Contains(t, string(article.HTML), fmt.Sprintf(`data-source-range="%s"`, blockRange), "the reported block is in the rendered article")

		// a reason issue is in the cases repository too, but it isn't a case
		reports, err := moderation_model.FindReportsByCase(t.Context(), caseIssue.ID)
		require.NoError(t, err)
		require.NotEmpty(t, reports)
		reasonIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: reports[0].IssueID})
		loginUser(t, admin.Name).MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/-/moderation/cases/%d", reasonIssue.Index)), http.StatusNotFound)
	})

	t.Run("RetryReturnsTheSameSubmission", func(t *testing.T) {
		before := countIssues(t)
		out := post(t, readerSession, reportBody{
			ClientToken: strings.ToUpper(token), Anchor: "whole",
			Reasons: []reportReason{{"something-else", "Changed my mind about the content."}},
		}, http.StatusOK)
		assert.Equal(t, "existing", out.Status)
		assert.Equal(t, []string{"doxxing", "no-source"}, out.Filed, "the first send wins")
		assert.Equal(t, before, countIssues(t))
	})

	t.Run("RepeatsAreDropped", func(t *testing.T) {
		before := countIssues(t)
		out := post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: commitSHA, Range: blockRange,
			Reasons: []reportReason{{"doxxing", "Again."}},
		}, http.StatusOK)
		assert.Equal(t, "already_reported", out.Status)
		assert.Equal(t, before, countIssues(t))

		out = post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: commitSHA, Range: blockRange,
			Reasons: []reportReason{{"doxxing", "Again."}, {"graphic-violence", "New reason."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		assert.Equal(t, []string{"graphic-violence"}, out.Filed)
		assert.Equal(t, []string{"doxxing"}, out.Repeated)
		assert.Equal(t, before+2, countIssues(t), "a new case for the new reason, and its report")

		// the whole article is another part: the same reason opens another case
		out = post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"doxxing", "The whole article."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		whole := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonDoxxing)
		require.NotNil(t, whole)
		assert.NotEqual(t, openCase(t, blockSection, moderation_model.ReasonDoxxing).IssueID, whole.IssueID)
	})

	t.Run("ConcurrentSubmissionsLandOnOneCase", func(t *testing.T) {
		// The requests are built here and checked after Wait: require (FailNow) may only be
		// called from the test's goroutine.
		sessions := []*TestSession{readerSession, otherSession}
		reqs := make([]*RequestWrapper, len(sessions))
		for i, s := range sessions {
			reqs[i] = NewRequestWithJSON(t, "POST", reportURL, reportBody{
				ClientToken: uuid.NewString(), Anchor: "whole",
				Reasons: []reportReason{{"off-topic-or-spam", "Advertising."}},
			})
			reqs[i].SetHeader("X-Csrf-Token", GetUserCSRFToken(t, s))
		}
		codes := make([]int, len(sessions))
		var wg sync.WaitGroup
		for i, s := range sessions {
			wg.Go(func() {
				codes[i] = s.MakeRequest(t, reqs[i], NoExpectedStatus).Code
			})
		}
		wg.Wait()
		assert.Equal(t, []int{http.StatusOK, http.StatusOK}, codes)
		assert.Equal(t, 1, unittest.GetCount(t, &moderation_model.Case{
			TargetRepoID: article.ID, SectionAnchor: moderation_model.SectionWholeArticle, Reason: moderation_model.ReasonOffTopicOrSpam,
		}))
		c := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonOffTopicOrSpam)
		require.NotNil(t, c)
		caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
		assert.Equal(t, moderation_service.PriorityNormal, caseIssue.Priority, "two submissions")

		// three submissions on the case: High. Reports on the article's other cases don't count.
		post(t, loginUser(t, admin.Name), reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"off-topic-or-spam", "Advertising."}},
		}, http.StatusOK)
		caseIssue = unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
		assert.Equal(t, moderation_service.PriorityHigh, caseIssue.Priority)
	})

	t.Run("DeadlinePassedStaysOnTop", func(t *testing.T) {
		post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"something-else", "Unsourced."}},
		}, http.StatusOK)
		// Request sources was applied and its deadline passed (the decision service is 1.6)
		c := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonSomethingElse)
		require.NotNil(t, c)
		_, err := db.GetEngine(t.Context()).ID(c.IssueID).Cols("decision").Update(&moderation_model.Case{Decision: moderation_model.DecisionSourcesRequested})
		require.NoError(t, err)
		_, err = db.GetEngine(t.Context()).ID(c.IssueID).Cols("deadline_unix").Update(&issues_model.Issue{DeadlineUnix: timeutil.TimeStampNow() - 60})
		require.NoError(t, err)

		post(t, otherSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"something-else", "Still unsourced."}},
		}, http.StatusOK)
		caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
		assert.Equal(t, moderation_service.PriorityDeadlinePassed, caseIssue.Priority, "a new report doesn't lower it")
	})

	t.Run("ChildSafetyFirst", func(t *testing.T) {
		post(t, otherSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"child-safety", "Endangers minors."}},
		}, http.StatusOK)
		c := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonChildSafety)
		require.NotNil(t, c)
		caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
		assert.Equal(t, moderation_service.PriorityChildSafety, caseIssue.Priority)
	})

	// ChangePart works on the cases the subtests above filed: it can't run on its own.
	t.Run("ChangePart", func(t *testing.T) {
		ctx := t.Context()
		violence := openCase(t, blockSection, moderation_model.ReasonGraphicViolence)
		require.NotNil(t, violence)

		_, err := moderation_service.ChangeCasePart(ctx, reader, violence.IssueID, moderation_model.SectionWholeArticle)
		assert.Error(t, err, "only moderators")
		_, err = moderation_service.ChangeCasePart(ctx, admin, violence.IssueID, "no-such-heading")
		assert.Error(t, err, "a part the article doesn't have")

		// no whole-article case for the reason: the case moves
		res, err := moderation_service.ChangeCasePart(ctx, admin, violence.IssueID, moderation_model.SectionWholeArticle)
		require.NoError(t, err)
		assert.False(t, res.Merged)
		assert.Equal(t, violence.IssueID, res.Case.IssueID)
		assert.Nil(t, openCase(t, blockSection, moderation_model.ReasonGraphicViolence))
		moved := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonGraphicViolence)
		require.NotNil(t, moved)
		assert.Equal(t, violence.IssueID, moved.IssueID)
		unittest.AssertExistsAndLoadBean(t, &moderation_model.Audit{CaseIssueID: violence.IssueID, Action: moderation_model.AuditPartChanged})

		// a whole-article doxxing case exists: the passage's doxxing case merges into it
		doxxing := openCase(t, blockSection, moderation_model.ReasonDoxxing)
		into := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonDoxxing)
		require.NotNil(t, doxxing)
		require.NotNil(t, into)
		res, err = moderation_service.ChangeCasePart(ctx, admin, doxxing.IssueID, moderation_model.SectionWholeArticle)
		require.NoError(t, err)
		assert.True(t, res.Merged)
		assert.Equal(t, into.IssueID, res.Case.IssueID)

		merged, err := moderation_model.GetCase(ctx, doxxing.IssueID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.ResolutionMerged, merged.Resolution)
		assert.Equal(t, into.IssueID, merged.MergedIntoIssueID)
		mergedIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: doxxing.IssueID})
		assert.True(t, mergedIssue.IsClosed)
		require.NoError(t, mergedIssue.LoadLabels(ctx))
		assert.Contains(t, labelNames(mergedIssue.Labels), moderation_model.LabelResolutionMerged)
		left, err := moderation_model.FindReportsByCase(ctx, doxxing.IssueID)
		require.NoError(t, err)
		assert.Empty(t, left)
		reports, err := moderation_model.FindReportsByCase(ctx, into.IssueID)
		require.NoError(t, err)
		assert.Len(t, reports, 2, "its own report and the merged one")
		for _, r := range reports {
			unittest.AssertExistsAndLoadBean(t, &issues_model.IssueDependency{IssueID: into.IssueID, DependencyID: r.IssueID})
		}
		unittest.AssertNotExistsBean(t, &issues_model.IssueDependency{IssueID: doxxing.IssueID})
		unittest.AssertExistsAndLoadBean(t, &moderation_model.Audit{CaseIssueID: doxxing.IssueID, Action: moderation_model.AuditMerged})

		// a closed case can't change part
		_, err = moderation_service.ChangeCasePart(ctx, admin, doxxing.IssueID, blockSection)
		assert.Error(t, err)
	})

	t.Run("InvalidReports", func(t *testing.T) {
		before := countIssues(t)
		for name, body := range map[string]reportBody{
			"NotAUUID":         {ClientToken: "abc", Anchor: "whole", Reasons: []reportReason{{"doxxing", "x"}}},
			"NoReason":         {ClientToken: uuid.NewString(), Anchor: "whole"},
			"UnknownReason":    {ClientToken: uuid.NewString(), Anchor: "whole", Reasons: []reportReason{{"rude", "x"}}},
			"NoExplanation":    {ClientToken: uuid.NewString(), Anchor: "whole", Reasons: []reportReason{{"doxxing", "  "}}},
			"ForgedRange":      {ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: commitSHA, Range: fmt.Sprintf("%d-%d", block.Start, block.End-1), Reasons: []reportReason{{"doxxing", "x"}}},
			"MalformedRange":   {ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: commitSHA, Range: "a-b", Reasons: []reportReason{{"doxxing", "x"}}},
			"UnknownCommit":    {ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: strings.Repeat("0", 40), Range: blockRange, Reasons: []reportReason{{"doxxing", "x"}}},
			"QuoteOnlyNoQuote": {ClientToken: uuid.NewString(), Anchor: "quote_only", CommitSHA: commitSHA, Reasons: []reportReason{{"doxxing", "x"}}},
		} {
			t.Run(name, func(t *testing.T) {
				post(t, readerSession, body, http.StatusUnprocessableEntity)
			})
		}
		assert.Equal(t, before, countIssues(t))
	})

	t.Run("QuoteOnly", func(t *testing.T) {
		out := post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "quote_only", CommitSHA: commitSHA,
			Quote: "  a passage\n in a table  ", Section: "user-content-no-such-heading",
			Reasons: []reportReason{{"hate-or-harassment", "Targets a person."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		sub, err := moderation_model.GetSubmission(t.Context(), out.SubmissionID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.AnchorQuoteOnly, sub.AnchorStatus)
		assert.Equal(t, "a passage in a table", sub.Quote, "whitespace collapsed")
		assert.Empty(t, sub.SectionAnchor, "a section the article doesn't have is dropped")
		assert.NotNil(t, openCase(t, moderation_model.SectionIntro, moderation_model.ReasonHateOrHarassment), "filed under the introduction")
	})

	t.Run("PrivateArticleIs404", func(t *testing.T) {
		_, err := db.GetEngine(t.Context()).ID(article.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		defer func() {
			_, err := db.GetEngine(t.Context()).ID(article.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
			require.NoError(t, err)
		}()
		before := countIssues(t)
		post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"doxxing", "x"}},
		}, http.StatusNotFound)
		assert.Equal(t, before, countIssues(t))
	})

	t.Run("ReportersCantReadTheCasesRepository", func(t *testing.T) {
		c := openCase(t, blockSection, moderation_model.ReasonNoSource)
		require.NotNil(t, c)
		caseIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID})
		require.Equal(t, reader.ID, caseIssue.PosterID, "the reporter opened the case")
		reports, err := moderation_model.FindReportsByCase(t.Context(), c.IssueID)
		require.NoError(t, err)
		require.NotEmpty(t, reports)
		reasonIssue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: reports[0].IssueID})
		adminSession := loginUser(t, admin.Name)
		for _, index := range []int64{caseIssue.Index, reasonIssue.Index} {
			issueURL := fmt.Sprintf("/%s/%s/issues/%d", casesRepo.OwnerName, casesRepo.Name, index)
			adminSession.MakeRequest(t, NewRequest(t, "GET", issueURL), http.StatusOK)
			readerSession.MakeRequest(t, NewRequest(t, "GET", issueURL), http.StatusNotFound)
		}
	})

	t.Run("CrossReferencesAreNotCreated", func(t *testing.T) {
		before := unittest.GetCount(t, &issues_model.Comment{IssueID: 1})
		post(t, otherSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"plagiarism-or-copyright", "Copied, see user2/repo1#1 and #1."}},
		}, http.StatusOK)
		assert.Equal(t, before, unittest.GetCount(t, &issues_model.Comment{IssueID: 1}), "no reference comment on a public issue")

		// The case title quotes the article's subject and headings, which authors write. The
		// service is called directly: the report URL is looked up by the subject's name.
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: article.ID})
		require.NoError(t, repo.LoadOwner(t.Context()))
		require.NoError(t, repo.LoadSubject(t.Context()))
		repo.SubjectRelation.Name = "See user2/repo1#1 and #1"
		_, err := moderation_service.SubmitReport(t.Context(), moderation_service.ReportInput{
			Reporter: other, Repo: repo, ClientToken: uuid.NewString(), Anchor: moderation_model.AnchorWhole,
			Reasons: []moderation_service.ReasonInput{{Reason: moderation_model.ReasonNoSource, Explanation: "No sources."}},
		})
		require.NoError(t, err)
		c := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonNoSource)
		require.NotNil(t, c)
		assert.Contains(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c.IssueID}).Title, "user2/repo1#1")
		assert.Equal(t, before, unittest.GetCount(t, &issues_model.Comment{IssueID: 1}), "no reference comment from the case title")
		unittest.AssertNotExistsBean(t, &issues_model.Comment{RefIssueID: c.IssueID})
	})

	// Last: it renames the article's README.
	t.Run("LowercaseReadme", func(t *testing.T) {
		resp, err := files_service.ChangeRepoFiles(t.Context(), article, article.Owner, &files_service.ChangeRepoFilesOptions{
			Files:     []*files_service.ChangeRepoFile{{Operation: "rename", FromTreePath: "README.md", TreePath: "readme.md"}},
			Message:   "lowercase readme",
			OldBranch: article.DefaultBranch,
			// no server runs the hooks in this test
			InternalPush: true,
		})
		require.NoError(t, err)
		out := post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: resp.Commit.SHA, Range: blockRange,
			Reasons: []reportReason{{"illegal-in-region", "Not allowed here."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		sub, err := moderation_model.GetSubmission(t.Context(), out.SubmissionID)
		require.NoError(t, err)
		assert.Equal(t, "readme.md", sub.TreePath, "the file the report was read from")
	})
}

func labelNames(labels []*issues_model.Label) []string {
	names := make([]string, len(labels))
	for i, l := range labels {
		names[i] = l.Name
	}
	return names
}

// Reports on a part of the article without a passage: a section by its heading, or the
// introduction. The article's README is rewritten with an introduction and two sections, so
// this has its own environment rather than changing the README TestModerationReport uses.
func TestModerationReportSection(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&setting.Moderation.Enabled, true)()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(t.Context()))
	require.NoError(t, article.LoadSubject(t.Context()))
	articleURL := fmt.Sprintf("/subject/%s/%s", article.SubjectRelation.Slug, article.Owner.Name)
	reportURL := articleURL + "/-/report"

	_, err := moderation_service.EnsureSetup(t.Context(), moderation_service.SetupOptions{Owner: admin})
	require.NoError(t, err)
	casesRepo, err := moderation_service.GetCasesRepo(t.Context())
	require.NoError(t, err)

	gitRepo, err := gitrepo.OpenRepository(t.Context(), article)
	require.NoError(t, err)
	defer gitRepo.Close()
	oldSHA, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
	require.NoError(t, err)
	const readme = "Intro text.\n\n## Early life\n\nText.\n\n## Career\n\nMore.\n"
	changed, err := files_service.ChangeRepoFiles(t.Context(), article, article.Owner, &files_service.ChangeRepoFilesOptions{
		Files:        []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", FromTreePath: "README.md", ContentReader: strings.NewReader(readme)}},
		Message:      "sections",
		OldBranch:    article.DefaultBranch,
		LastCommitID: oldSHA,
		// no server runs the hooks in this test
		InternalPush: true,
	})
	require.NoError(t, err)
	commitSHA := changed.Commit.SHA

	const career, earlyLife = "user-content-career", "user-content-early-life"
	var careerParagraph markdown.SourceBlock
	for _, b := range markdown.SourceBlocks(t.Context(), []byte(readme)) {
		if b.Kind == "paragraph" && b.SectionAnchor == career {
			careerParagraph = b
		}
	}
	require.NotZero(t, careerParagraph.End)

	readerSession := loginUser(t, reader.Name)
	otherSession := loginUser(t, other.Name)
	post := func(t *testing.T, s *TestSession, body any, status int) *routers_moderation.ReportResponse {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", reportURL, body)
		req.SetHeader("X-Csrf-Token", GetUserCSRFToken(t, s))
		resp := s.MakeRequest(t, req, status)
		if status != http.StatusOK {
			return nil
		}
		var out routers_moderation.ReportResponse
		DecodeJSON(t, resp, &out)
		return &out
	}
	section := func(token, part string, reasons ...reportReason) reportBody {
		return reportBody{ClientToken: token, Anchor: "section", CommitSHA: commitSHA, Section: part, Reasons: reasons}
	}
	openCase := func(t *testing.T, part string, reason moderation_model.Reason) *moderation_model.Case {
		t.Helper()
		c, err := moderation_model.FindOpenCase(t.Context(), article.ID, part, reason)
		require.NoError(t, err)
		return c
	}
	countIssues := func(t *testing.T) int {
		t.Helper()
		return unittest.GetCount(t, &issues_model.Issue{RepoID: casesRepo.ID})
	}

	t.Run("SectionOnly", func(t *testing.T) {
		out := post(t, readerSession, section(uuid.NewString(), career, reportReason{"no-source", "No source for the dates."}), http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		sub, err := moderation_model.GetSubmission(t.Context(), out.SubmissionID)
		require.NoError(t, err)
		assert.Equal(t, moderation_model.AnchorSection, sub.AnchorStatus)
		assert.Equal(t, career, sub.SectionAnchor)
		assert.Equal(t, commitSHA, sub.CommitSHA)
		assert.Empty(t, sub.Quote)
		assert.Zero(t, sub.SourceEnd)
		c := openCase(t, career, moderation_model.ReasonNoSource)
		require.NotNil(t, c)
		assert.Equal(t, "Career", c.SectionTitle)

		// another reason on the same part is its own case
		out = post(t, readerSession, section(uuid.NewString(), career, reportReason{"doxxing", "A home address."}), http.StatusOK)
		assert.Equal(t, []string{"doxxing"}, out.Filed)
		doxxing := openCase(t, career, moderation_model.ReasonDoxxing)
		require.NotNil(t, doxxing)
		assert.NotEqual(t, c.IssueID, doxxing.IssueID)

		// the introduction
		out = post(t, readerSession, section(uuid.NewString(), moderation_model.SectionIntro, reportReason{"off-topic-or-spam", "An advert."}), http.StatusOK)
		sub, err = moderation_model.GetSubmission(t.Context(), out.SubmissionID)
		require.NoError(t, err)
		assert.Empty(t, sub.SectionAnchor, "stored as a passage before the first heading is")
		intro := openCase(t, moderation_model.SectionIntro, moderation_model.ReasonOffTopicOrSpam)
		require.NotNil(t, intro)
		assert.Empty(t, intro.SectionTitle)
	})

	t.Run("SectionUnknown", func(t *testing.T) {
		before := countIssues(t)
		for name, body := range map[string]reportBody{
			"NotAHeading":  section(uuid.NewString(), "user-content-no-such-heading", reportReason{"doxxing", "x"}),
			"WholeAsPart":  section(uuid.NewString(), "", reportReason{"doxxing", "x"}),
			"ShortCommit":  {ClientToken: uuid.NewString(), Anchor: "section", CommitSHA: commitSHA[:7], Section: career, Reasons: []reportReason{{"doxxing", "x"}}},
			"OldRevision":  {ClientToken: uuid.NewString(), Anchor: "section", CommitSHA: oldSHA, Section: career, Reasons: []reportReason{{"doxxing", "x"}}},
			"UnknownChars": section(uuid.NewString(), "<script>", reportReason{"doxxing", "x"}),
		} {
			t.Run(name, func(t *testing.T) {
				post(t, readerSession, body, http.StatusUnprocessableEntity)
			})
		}
		assert.Equal(t, before, countIssues(t))
	})

	t.Run("SectionRepeats", func(t *testing.T) {
		// the same reader, reason and section: a repeat, nothing written
		before := countIssues(t)
		out := post(t, readerSession, section(uuid.NewString(), career, reportReason{"no-source", "Still no source."}), http.StatusOK)
		assert.Equal(t, "already_reported", out.Status)
		assert.Equal(t, []string{"no-source"}, out.Repeated)
		assert.Equal(t, before, countIssues(t))

		// an exact passage in the section first, then the section: a repeat too
		out = post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "exact", CommitSHA: commitSHA,
			Range:   fmt.Sprintf("%d-%d", careerParagraph.Start, careerParagraph.End),
			Reasons: []reportReason{{"plagiarism-or-copyright", "Copied from a blog."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		out = post(t, readerSession, section(uuid.NewString(), career,
			reportReason{"plagiarism-or-copyright", "The whole section is copied."},
			reportReason{"graphic-violence", "A violent description."},
		), http.StatusOK)
		assert.Equal(t, "filed", out.Status)
		assert.Equal(t, []string{"plagiarism-or-copyright"}, out.Repeated)
		assert.Equal(t, []string{"graphic-violence"}, out.Filed, "the other reason is still filed")

		// another reader joins the open case
		c := openCase(t, career, moderation_model.ReasonNoSource)
		out = post(t, otherSession, section(uuid.NewString(), career, reportReason{"no-source", "No source."}), http.StatusOK)
		assert.Equal(t, []string{"no-source"}, out.Filed)
		assert.Equal(t, c.IssueID, openCase(t, career, moderation_model.ReasonNoSource).IssueID)
		reports, err := moderation_model.FindReportsByCase(t.Context(), c.IssueID)
		require.NoError(t, err)
		assert.Len(t, reports, 2)
	})

	t.Run("SectionRetry", func(t *testing.T) {
		token := uuid.NewString()
		body := section(token, earlyLife, reportReason{"hate-or-harassment", "Targets a person."})
		first := post(t, readerSession, body, http.StatusOK)
		assert.Equal(t, "filed", first.Status)
		before := countIssues(t)
		again := post(t, readerSession, body, http.StatusOK)
		assert.Equal(t, "existing", again.Status)
		assert.Equal(t, first.SubmissionID, again.SubmissionID)
		assert.Equal(t, first.Filed, again.Filed)
		assert.Equal(t, before, countIssues(t))
	})

	t.Run("WholeIsSeparate", func(t *testing.T) {
		out := post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"no-source", "Nothing in it is sourced."}},
		}, http.StatusOK)
		assert.Equal(t, "filed", out.Status, "the whole article isn't the Career part")
		whole := openCase(t, moderation_model.SectionWholeArticle, moderation_model.ReasonNoSource)
		require.NotNil(t, whole)
		assert.NotEqual(t, openCase(t, career, moderation_model.ReasonNoSource).IssueID, whole.IssueID)
	})

	t.Run("FormData", func(t *testing.T) {
		formURL := reportURL + "/form"
		get := func(t *testing.T, url string, status int) *routers_moderation.ReportFormResponse {
			t.Helper()
			resp := readerSession.MakeRequest(t, NewRequest(t, "GET", url), status)
			if status != http.StatusOK {
				return nil
			}
			var out routers_moderation.ReportFormResponse
			DecodeJSON(t, resp, &out)
			return &out
		}

		out := get(t, formURL, http.StatusOK)
		assert.Equal(t, commitSHA, out.CommitSHA, "the default branch head")
		assert.Equal(t, []moderation_service.ArticlePart{
			{ID: moderation_model.SectionIntro, Kind: moderation_service.PartIntro},
			{ID: earlyLife, Kind: moderation_service.PartSection, Title: "Early life"},
			{ID: career, Kind: moderation_service.PartSection, Title: "Career"},
			{ID: moderation_model.SectionWholeArticle, Kind: moderation_service.PartWhole},
		}, out.Parts)

		require.Len(t, out.Reasons, len(moderation_model.ReportReasons()))
		for i, r := range moderation_model.ReportReasons() {
			got := out.Reasons[i]
			assert.Equal(t, string(r.Reason), got.Key)
			assert.Equal(t, string(r.Group), got.Group)
			// a missing locale key would come back as the key itself (help.report.…)
			assert.NotContains(t, got.Name, "report.", r.Reason)
			assert.NotContains(t, got.Description, "report.", r.Reason)
		}
		assert.Equal(t, "Child safety", out.Reasons[0].Name)
		assert.Equal(t, "No source", out.Reasons[6].Name)
		assert.Equal(t, "Something else", out.Reasons[9].Name)
		assert.Equal(t, "Anything not listed above.", out.Reasons[9].Description)

		// an older revision: its own parts
		old := get(t, formURL+"?commit="+oldSHA, http.StatusOK)
		assert.Equal(t, oldSHA, old.CommitSHA)
		assert.NotContains(t, old.Parts, moderation_service.ArticlePart{ID: career, Kind: moderation_service.PartSection, Title: "Career"})
		assert.Equal(t, moderation_service.PartWhole, old.Parts[len(old.Parts)-1].Kind)

		get(t, formURL+"?commit="+strings.Repeat("0", 40), http.StatusUnprocessableEntity)
		get(t, formURL+"?commit=abc", http.StatusUnprocessableEntity)

		// signed out: the sign-in page
		MakeRequest(t, NewRequest(t, "GET", formURL), http.StatusSeeOther)

		t.Run("OffIs404", func(t *testing.T) {
			defer test.MockVariableValue(&setting.Moderation.Enabled, false)()
			get(t, formURL, http.StatusNotFound)
		})

		t.Run("PrivateArticleIs404", func(t *testing.T) {
			_, err := db.GetEngine(t.Context()).ID(article.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
			require.NoError(t, err)
			defer func() {
				_, err := db.GetEngine(t.Context()).ID(article.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
				require.NoError(t, err)
			}()
			get(t, formURL, http.StatusNotFound)
		})
	})

	t.Run("ResponseFields", func(t *testing.T) {
		early := moderation_service.ArticlePart{ID: earlyLife, Kind: moderation_service.PartSection, Title: "Early life"}

		token := uuid.NewString()
		body := section(token, earlyLife, reportReason{"no-source", "Undated claims."}, reportReason{"doxxing", "A phone number."})
		first := post(t, readerSession, body, http.StatusOK)
		assert.Equal(t, "filed", first.Status)
		assert.Equal(t, early, first.Part)
		assert.Equal(t, []string{"no-source", "doxxing"}, first.Opened)
		assert.Empty(t, first.Joined)

		joined := post(t, otherSession, section(uuid.NewString(), earlyLife, reportReason{"no-source", "No source."}), http.StatusOK)
		assert.Equal(t, early, joined.Part)
		assert.Empty(t, joined.Opened)
		assert.Equal(t, []string{"no-source"}, joined.Joined)

		// a retry answers what the first send did, even though another reader joined since
		again := post(t, readerSession, body, http.StatusOK)
		assert.Equal(t, "existing", again.Status)
		assert.Equal(t, early, again.Part)
		assert.ElementsMatch(t, first.Opened, again.Opened)
		assert.Empty(t, again.Joined)
		retried := post(t, otherSession, section(uuid.NewString(), earlyLife, reportReason{"no-source", "Again."}), http.StatusOK)
		assert.Equal(t, "already_reported", retried.Status)
		assert.Equal(t, early, retried.Part, "the part is there when nothing was filed")
		assert.Empty(t, retried.Opened)
		assert.Empty(t, retried.Joined)

		whole := post(t, readerSession, reportBody{
			ClientToken: uuid.NewString(), Anchor: "whole",
			Reasons: []reportReason{{"adult-sexual-content", "Explicit images."}},
		}, http.StatusOK)
		assert.Equal(t, moderation_service.ArticlePart{ID: moderation_model.SectionWholeArticle, Kind: moderation_service.PartWhole}, whole.Part)
		assert.Equal(t, []string{"adult-sexual-content"}, whole.Opened)

		intro := post(t, readerSession, section(uuid.NewString(), moderation_model.SectionIntro, reportReason{"illegal-in-region", "Not allowed here."}), http.StatusOK)
		assert.Equal(t, moderation_service.ArticlePart{ID: moderation_model.SectionIntro, Kind: moderation_service.PartIntro}, intro.Part)

		// the retry of a joined report says joined
		joinedToken := uuid.NewString()
		joinBody := section(joinedToken, earlyLife, reportReason{"doxxing", "The same phone number."})
		joinedFirst := post(t, otherSession, joinBody, http.StatusOK)
		assert.Equal(t, []string{"doxxing"}, joinedFirst.Joined)
		joinedAgain := post(t, otherSession, joinBody, http.StatusOK)
		assert.Equal(t, "existing", joinedAgain.Status)
		assert.Equal(t, []string{"doxxing"}, joinedAgain.Joined)
		assert.Empty(t, joinedAgain.Opened)
	})
}
