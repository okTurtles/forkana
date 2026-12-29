// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportOutcome(t *testing.T) {
	type meta = issues_model.ModerationDecisionMeta
	resolved := &meta{Decision: moderation_model.DecisionResolved}
	requested := &meta{Decision: moderation_model.DecisionSourcesRequested}
	for name, tc := range map[string]struct {
		verdict    moderation_model.Verdict
		held       bool
		resolution string
		d          *meta
		want       Outcome
	}{
		"Held":              {verdict: moderation_model.VerdictPending, held: true, d: requested, want: Outcome{Kind: OutcomeInReview}},
		"Undecided":         {verdict: moderation_model.VerdictPending, want: Outcome{Kind: OutcomeInReview}},
		"FiledAfterReopen":  {verdict: moderation_model.VerdictPending, d: resolved, want: Outcome{Kind: OutcomeInReview}},
		"Requested":         {verdict: moderation_model.VerdictPending, d: requested, want: Outcome{Kind: OutcomeSourcesRequested}},
		"RequestedAgain":    {verdict: moderation_model.VerdictDismissed, d: requested, want: Outcome{Kind: OutcomeSourcesRequested}},
		"RequestClosed":     {verdict: moderation_model.VerdictUpheld, resolution: moderation_model.ResolutionArticleRemoved, d: requested, want: Outcome{Kind: OutcomeArticleRemoved}},
		"Dismissed":         {verdict: moderation_model.VerdictDismissed, d: &meta{Decision: moderation_model.DecisionDismissed}, want: Outcome{Kind: OutcomeNoAction}},
		"Resolved":          {verdict: moderation_model.VerdictUpheld, d: resolved, want: Outcome{OutcomeUpheld, ActionFixed}},
		"SectionRemoved":    {verdict: moderation_model.VerdictUpheld, d: &meta{Decision: moderation_model.DecisionRemoved, Scope: moderation_model.RemoveSection}, want: Outcome{OutcomeUpheld, ActionSectionRemoved}},
		"ArticleRemoved":    {verdict: moderation_model.VerdictUpheld, d: &meta{Decision: moderation_model.DecisionRemoved, Scope: moderation_model.RemoveArticle}, want: Outcome{OutcomeUpheld, ActionArticleRemoved}},
		"NoDecisionKnown":   {verdict: moderation_model.VerdictUpheld, want: Outcome{Kind: OutcomeUpheld}},
		"ClosedWithArticle": {verdict: moderation_model.VerdictClosed, d: requested, want: Outcome{Kind: OutcomeArticleRemoved}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, reportOutcome(&moderation_model.Report{Verdict: tc.verdict, OnHold: tc.held}, &moderation_model.Case{Resolution: tc.resolution}, tc.d))
		})
	}
}

func TestTellsOwner(t *testing.T) {
	remove := func(scope, action string) *issues_model.ModerationDecisionMeta {
		return &issues_model.ModerationDecisionMeta{Decision: moderation_model.DecisionRemoved, Scope: scope, OwnerAction: action}
	}
	other := func(decision string) *issues_model.ModerationDecisionMeta {
		return &issues_model.ModerationDecisionMeta{Decision: decision}
	}
	section, article := moderation_model.RemoveSection, moderation_model.RemoveArticle
	for name, tc := range map[string]struct {
		was, now        *issues_model.ModerationDecisionMeta
		keepWarning     bool
		requested       bool // sources were requested since the reopen
		owner, warned   bool
		reversedScope   string
		reversedWarning bool
	}{
		"Dismissed":             {now: other(moderation_model.DecisionDismissed)},
		"Resolved":              {now: other(moderation_model.DecisionResolved)},
		"SourcesRequested":      {now: other(moderation_model.DecisionSourcesRequested), owner: true},
		"Removed":               {now: remove(section, OwnerActionNone), owner: true},
		"Warned":                {now: remove(section, OwnerActionWarn), owner: true, warned: true},
		"DismissedToRemoved":    {was: other(moderation_model.DecisionDismissed), now: remove(article, OwnerActionNone), owner: true},
		"ArticleAgain":          {was: remove(article, OwnerActionNone), now: remove(article, OwnerActionNone)},
		"ArticleAgainRequested": {was: remove(article, OwnerActionNone), now: remove(article, OwnerActionNone), requested: true, owner: true},
		"ArticleWarningKept":    {was: remove(article, OwnerActionWarn), now: remove(article, OwnerActionWarn), keepWarning: true},
		"SectionAgain":          {was: remove(section, OwnerActionNone), now: remove(section, OwnerActionNone), owner: true},
		"SectionWarningKept":    {was: remove(section, OwnerActionWarn), now: remove(section, OwnerActionWarn), keepWarning: true, owner: true},
		"WarnedAnew":            {was: remove(article, OwnerActionWarn), now: remove(article, OwnerActionWarn), warned: true},
		"WarningAdded":          {was: remove(article, OwnerActionNone), now: remove(article, OwnerActionWarn), warned: true},
		"WarningDropped":        {was: remove(article, OwnerActionWarn), now: remove(article, OwnerActionNone), warned: true, reversedWarning: true},
		"SectionToArticle":      {was: remove(section, OwnerActionNone), now: remove(article, OwnerActionNone), owner: true},
		"ArticleToSection":      {was: remove(article, OwnerActionNone), now: remove(section, OwnerActionNone), owner: true, reversedScope: article},
		"RemovedToDismissed":    {was: remove(article, OwnerActionWarn), now: other(moderation_model.DecisionDismissed), owner: true, warned: true, reversedScope: article, reversedWarning: true},
		"DismissedToResolved":   {was: other(moderation_model.DecisionDismissed), now: other(moderation_model.DecisionResolved)},
	} {
		t.Run(name, func(t *testing.T) {
			tc.now.WarningKept = tc.keepWarning
			setReversed(tc.now, tc.was)
			assert.Equal(t, tc.reversedScope, tc.now.ReversedScope)
			assert.Equal(t, tc.reversedWarning, tc.now.ReversedWarning)
			d := &decisionRun{requested: tc.requested}
			if tc.was != nil {
				d.prior = &issues_model.Comment{Type: issues_model.CommentTypeModerationDecision, CommentMetaData: &issues_model.CommentMetaData{ModerationDecision: tc.was}}
			}
			owner, warned := d.tellsOwner(tc.now)
			assert.Equal(t, tc.owner, owner)
			assert.Equal(t, tc.warned, warned)
		})
	}
}

func TestModerationNotices(t *testing.T) {
	f := setupAssignTest(t, "notices-moderation", "notices-cases")
	ctx := t.Context()
	m := f.m
	spam, noSource := moderation_model.ReasonOffTopicOrSpam, moderation_model.ReasonNoSource
	const alert, outcome = activities_model.NotificationSourceModeration, activities_model.NotificationSourceModerationOutcome

	reset := func(t *testing.T) {
		t.Helper()
		f.reset(t)
		untombstone(t, 1)
		_, err := db.Exec(ctx, "DELETE FROM notification")
		require.NoError(t, err)
	}
	rows := func(t *testing.T, source activities_model.NotificationSource, userID int64) activities_model.NotificationList {
		t.Helper()
		nl := activities_model.NotificationList{}
		require.NoError(t, db.GetEngine(ctx).Where("source = ? AND user_id = ?", source, userID).Asc("id").Find(&nl))
		return nl
	}
	count := func(t *testing.T) int { t.Helper(); return unittest.GetCount(t, &activities_model.Notification{}) }
	unread := func(t *testing.T, source activities_model.NotificationSource, userID int64) int {
		t.Helper()
		n := 0
		for _, row := range rows(t, source, userID) {
			if row.Status == activities_model.NotificationStatusUnread {
				n++
			}
		}
		return n
	}
	markRead := func(t *testing.T) {
		t.Helper()
		_, err := db.Exec(ctx, "UPDATE notification SET status = ?", activities_model.NotificationStatusRead)
		require.NoError(t, err)
	}
	// notice is what the user's newest row says
	notice := func(t *testing.T, source activities_model.NotificationSource, userID int64) *Notice {
		t.Helper()
		nl := rows(t, source, userID)
		require.NotEmpty(t, nl)
		notices, err := LoadNotices(ctx, nl)
		require.NoError(t, err)
		n := notices[nl[len(nl)-1].ID]
		require.NotNil(t, n)
		return n
	}
	decide := func(t *testing.T, issue *issues_model.Issue, in DecisionInput) {
		t.Helper()
		_, err := ApplyDecision(ctx, m, issue.ID, in)
		require.NoError(t, err)
	}
	reopen := func(t *testing.T, issue *issues_model.Issue) {
		t.Helper()
		before := count(t)
		_, err := ReopenCase(ctx, m, issue.ID, "Again.")
		require.NoError(t, err)
		_, err = AssignToMe(ctx, m, issue.ID)
		require.NoError(t, err)
		assert.Equal(t, before, count(t), "a reopen tells nobody")
	}
	mine := func(name, section string, reason moderation_model.Reason) queueCase {
		return queueCase{name: name, repo: 1, section: section, title: section, reason: reason, created: 3, assignee: m.ID, assigned: 1}
	}
	target := func(t *testing.T, issue *issues_model.Issue, userID int64) {
		t.Helper()
		_, err := db.Exec(ctx, "UPDATE moderation_case SET target_user_id = ? WHERE issue_id = ?", userID, issue.ID)
		require.NoError(t, err)
	}
	dismissed := DecisionInput{Decision: moderation_model.DecisionDismissed, OwnerNote: "Fine.", ReporterNote: "It is on topic."}
	resolved := DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Thanks."}
	requested := DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Please add one."}

	t.Run("DismissedThenResolved", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", spam)})["c"]
		addReasonIssues(t, f.casesRepo, c, spam, []int64{8, 9}, false)
		addReasonIssues(t, f.casesRepo, c, spam, []int64{10}, true)
		decide(t, c, dismissed)
		assert.Equal(t, 2, count(t), "the two reporters; not the held one, nor the owner")
		n := notice(t, outcome, 8)
		require.Len(t, n.Reasons, 1)
		assert.Equal(t, OutcomeNoAction, n.Result)
		assert.Equal(t, "It is on topic.", n.Reasons[0].Note)
		assert.Equal(t, "career", n.Reasons[0].Part.Title)

		markRead(t)
		reopen(t, c)
		decide(t, c, dismissed)
		assert.Zero(t, unread(t, outcome, 8), "the same outcome tells nobody")

		reopen(t, c)
		decide(t, c, resolved)
		assert.Equal(t, 1, unread(t, outcome, 8))
		assert.Len(t, rows(t, outcome, 8), 1, "the same row")
		assert.Equal(t, Outcome{OutcomeUpheld, ActionFixed}, notice(t, outcome, 8).Reasons[0].Outcome)
		assert.Empty(t, rows(t, alert, 2))

		// The held report was detached by the first decision. Detaching it again must not roll
		// back the verdicts given before it.
		for _, r := range reportsOf(t, c.ID) {
			want := moderation_model.VerdictUpheld
			if r.OnHold {
				want = moderation_model.VerdictPending
			}
			assert.Equal(t, want, r.Verdict)
		}
	})

	t.Run("OneSendTwoCases", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("a", "career", spam), mine("b", "career", noSource)})
		_, sub := addReport(t, f.casesRepo, c["a"], spam, 8, &moderation_model.Submission{}, false)
		reporter := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8})
		second := &issues_model.Issue{RepoID: f.casesRepo.ID, Repo: f.casesRepo, Title: "report", PosterID: 8, Poster: reporter}
		require.NoError(t, issues_model.NewIssue(ctx, f.casesRepo, second, nil, nil))
		require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{IssueID: second.ID, SubmissionID: sub.ID, CaseIssueID: c["b"].ID, ReporterID: 8, Reason: noSource}))
		require.NoError(t, issues_model.CreateIssueDependency(ctx, reporter, c["b"], second))

		decide(t, c["b"], dismissed)
		n := notice(t, outcome, 8)
		require.Len(t, n.Reasons, 2)
		assert.Equal(t, OutcomeInReview, n.Reasons[0].Kind)
		assert.Equal(t, OutcomeNoAction, n.Reasons[1].Kind)
		assert.Equal(t, OutcomeNoAction, n.Result, "of the decided reasons")

		markRead(t)
		decide(t, c["a"], resolved)
		assert.Len(t, rows(t, outcome, 8), 1)
		assert.Equal(t, 1, unread(t, outcome, 8))
		assert.Empty(t, notice(t, outcome, 8).Result, "mixed")

		// both cases again, still open, closed by one decision
		reset(t)
		_, err := db.Exec(ctx, "UPDATE moderation_report SET verdict = ? WHERE submission_id = ?", moderation_model.VerdictPending, sub.ID)
		require.NoError(t, err)
		c2 := createQueueCases(t, f.casesRepo, []queueCase{mine("a", "life", spam), mine("b", "life", noSource)})
		_, err = db.Exec(ctx, "UPDATE moderation_report SET case_issue_id = ? WHERE issue_id = ?", c2["b"].ID, second.ID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE moderation_report SET case_issue_id = ? WHERE submission_id = ? AND issue_id <> ?", c2["a"].ID, sub.ID, second.ID)
		require.NoError(t, err)
		decide(t, c2["a"], removeArticle("Removed."))
		assert.Len(t, rows(t, outcome, 8), 1, "one row for both cases")
		n = notice(t, outcome, 8)
		assert.Equal(t, Outcome{OutcomeUpheld, ActionArticleRemoved}, n.Reasons[0].Outcome)
		assert.Equal(t, OutcomeArticleRemoved, n.Reasons[1].Kind)
		assert.Len(t, rows(t, alert, 2), 1, "the owner hears of the removal once")
	})

	t.Run("RequestSources", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", noSource)})["c"]
		addReasonIssues(t, f.casesRepo, c, noSource, []int64{8}, false)
		decide(t, c, requested)
		n := notice(t, alert, 2)
		assert.Equal(t, NoticeSourcesRequested, n.Kind)
		assert.Equal(t, "Please add one.", n.Note)
		assert.NotZero(t, n.DeadlineUnix)
		assert.Empty(t, n.Reason)
		r := notice(t, outcome, 8)
		assert.Equal(t, OutcomeSourcesRequested, r.Result)
		assert.Equal(t, n.DeadlineUnix, r.Reasons[0].DeadlineUnix)
		assert.Empty(t, r.Reasons[0].Note, "never the note to the owner")

		decide(t, c, resolved)
		assert.Zero(t, unread(t, alert, 2), "the request is over")
		assert.Len(t, rows(t, alert, 2), 1)
	})

	t.Run("RequestEndsWithTheArticle", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("a", "career", noSource), mine("b", "life", spam)})
		decide(t, c["a"], requested)
		decide(t, c["b"], removeArticle("Removed."))
		assert.Len(t, rows(t, alert, 2), 2)
		assert.Equal(t, 1, unread(t, alert, 2), "only the removal")
	})

	t.Run("MergedBackIntoReview", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("from", "career", noSource), mine("into", moderation_model.SectionWholeArticle, noSource)})
		addReasonIssues(t, f.casesRepo, c["from"], noSource, []int64{8}, false)
		decide(t, c["from"], requested)
		_, err := ChangeCasePart(ctx, m, c["from"].ID, moderation_model.SectionWholeArticle)
		require.NoError(t, err)
		assert.Equal(t, OutcomeInReview, notice(t, outcome, 8).Result)
		assert.Zero(t, unread(t, alert, 2), "the request is over")
	})

	t.Run("RequestAfterReopenEndsWithTheArticle", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("a", "career", noSource), mine("b", "life", spam)})
		addReasonIssues(t, f.casesRepo, c["a"], noSource, []int64{8}, false)
		decide(t, c["a"], resolved)
		reopen(t, c["a"])
		decide(t, c["a"], requested)
		assert.Equal(t, OutcomeSourcesRequested, notice(t, outcome, 8).Result)
		markRead(t)
		decide(t, c["b"], removeArticle("Removed."))
		assert.Equal(t, 1, unread(t, outcome, 8))
		assert.Equal(t, OutcomeArticleRemoved, notice(t, outcome, 8).Result, "no deadline for an article that is gone")
	})

	t.Run("WarnThenReverse", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", spam)})["c"]
		target(t, c, 2)
		in := removeArticle("Removed.")
		in.OwnerAction = OwnerActionWarn
		decide(t, c, in)
		n := notice(t, alert, 2)
		assert.Equal(t, NoticeWarning, n.Kind)
		assert.Equal(t, moderation_model.RemoveArticle, n.Scope)
		assert.Equal(t, spam, n.Reason)

		reopen(t, c)
		decide(t, c, dismissed)
		n = notice(t, alert, 2)
		assert.Equal(t, NoticeReversed, n.Kind)
		assert.Equal(t, moderation_model.RemoveArticle, n.ReversedScope)
		assert.True(t, n.ReversedWarning)
		assert.Equal(t, 1, unread(t, alert, 2), "the reversal replaces the warning")
	})

	t.Run("RemovedAgainAfterRequest", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", noSource)})["c"]
		decide(t, c, removeArticle("Removed."))
		reopen(t, c)
		decide(t, c, requested)
		assert.Equal(t, NoticeSourcesRequested, notice(t, alert, 2).Kind)
		decide(t, c, removeArticle("No source came."))
		n := notice(t, alert, 2)
		assert.Equal(t, NoticeRemoved, n.Kind)
		assert.Equal(t, "No source came.", n.Note)
	})

	t.Run("WarningOutlivesRequest", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", noSource)})["c"]
		target(t, c, 9) // warned, but no longer the owner
		in := removeArticle("Removed.")
		in.OwnerAction = OwnerActionWarn
		decide(t, c, in)
		reopen(t, c)
		decide(t, c, requested)
		assert.Equal(t, 1, unread(t, alert, 9), "the warning is still in force")
		assert.Equal(t, 2, unread(t, alert, 2), "the removal and the request")

		decide(t, c, in) // the warning is kept
		assert.Equal(t, 1, unread(t, alert, 9))
		assert.Len(t, rows(t, alert, 9), 1)
		assert.Equal(t, activities_model.NotificationStatusRead, rows(t, alert, 2)[1].Status, "the request is over")

		reopen(t, c)
		decide(t, c, dismissed)
		assert.Equal(t, 1, unread(t, alert, 9), "the reversal replaces the warning")
		assert.Equal(t, 1, unread(t, alert, 2), "the reversal replaces the removals")
		assert.Equal(t, NoticeReversed, notice(t, alert, 9).Kind)
	})

	t.Run("Transferred", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", spam)})["c"]
		target(t, c, 9) // warned, but no longer the owner
		in := removeArticle("Removed.")
		in.OwnerAction = OwnerActionWarn
		decide(t, c, in)
		assert.Equal(t, NoticeWarning, notice(t, alert, 9).Kind)
		assert.Equal(t, NoticeRemoved, notice(t, alert, 2).Kind, "the owner now isn't told of it")

		reopen(t, c)
		decide(t, c, removeArticle("Still removed."))
		assert.Len(t, rows(t, alert, 2), 1, "nothing new for the owner now")
		assert.True(t, notice(t, alert, 9).ReversedWarning)
	})

	t.Run("Organization", func(t *testing.T) {
		reset(t)
		untombstone(t, 3)
		spec := mine("c", "career", noSource)
		spec.repo = 3
		c := createQueueCases(t, f.casesRepo, []queueCase{spec})["c"]
		decide(t, c, requested)
		assert.Len(t, rows(t, alert, 2), 1, "the owners team's member")
		assert.Equal(t, 1, count(t))
	})

	t.Run("Escalated", func(t *testing.T) {
		reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{mine("c", "career", spam)})["c"]
		addReasonIssues(t, f.casesRepo, c, spam, []int64{8}, false)
		decide(t, c, DecisionInput{Decision: moderation_model.DecisionEscalated, AdminNote: "Please look."})
		assert.Zero(t, count(t))
	})

	t.Run("Queries", func(t *testing.T) {
		reset(t)
		specs := make([]queueCase, 0, 20)
		for i := range 20 {
			specs = append(specs, mine(string(rune('a'+i)), "s"+string(rune('a'+i)), noSource))
		}
		for _, c := range createQueueCases(t, f.casesRepo, specs) {
			addReasonIssues(t, f.casesRepo, c, noSource, []int64{8}, false)
			decide(t, c, requested)
		}
		nl := append(rows(t, alert, 2), rows(t, outcome, 8)...)
		require.Len(t, nl, 40)
		counter := &queryCounter{}
		db.GetXORMEngineForTesting().AddHook(counter)
		t.Cleanup(func() { counter.active.Store(false) })
		queries := func(nl activities_model.NotificationList) int64 {
			counter.n.Store(0)
			counter.active.Store(true)
			notices, err := LoadNotices(ctx, nl)
			counter.active.Store(false)
			require.NoError(t, err)
			require.Len(t, notices, len(nl))
			return counter.n.Load()
		}
		assert.Equal(t, queries(nl[19:21]), queries(nl))
	})
}
