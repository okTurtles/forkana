// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation_test

import (
	"testing"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	"code.gitea.io/gitea/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestModerationRecords(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	// The fixture issues 1 and 5 stand for case issues: their repository is the cases repo.
	defer test.MockVariableValue(&setting.Moderation.Org, "user2")()
	defer test.MockVariableValue(&setting.Moderation.Repo, "repo1")()

	// issue 1 is open, issue 5 is closed (fixtures)
	open := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 1})
	require.False(t, open.IsClosed)
	closed := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: 5})
	require.True(t, closed.IsClosed)

	doxxing := moderation_model.ReasonDoxxing
	require.NoError(t, moderation_model.InsertCase(ctx, &moderation_model.Case{
		IssueID: closed.ID, Kind: moderation_model.CaseKindArticle, TargetRepoID: 42, TargetUserID: 2,
		SectionAnchor: "history", Reason: doxxing, Decision: moderation_model.DecisionRemoved,
	}))
	c, err := moderation_model.FindOpenCase(ctx, 42, "history", doxxing)
	require.NoError(t, err)
	assert.Nil(t, c, "a closed case isn't the open case")
	removedBefore, err := moderation_model.HasPriorRemoval(ctx, 42, 0)
	require.NoError(t, err)
	assert.True(t, removedBefore)
	removedBefore, err = moderation_model.HasPriorRemoval(ctx, 42, closed.ID)
	require.NoError(t, err)
	assert.False(t, removedBefore, "the case itself isn't before it")
	removedBefore, err = moderation_model.HasPriorRemoval(ctx, 43, 0)
	require.NoError(t, err)
	assert.False(t, removedBefore)
	_, err = db.GetEngine(ctx).ID(closed.ID).Cols("resolution").Update(&moderation_model.Case{Resolution: moderation_model.ResolutionOverturned})
	require.NoError(t, err)
	removedBefore, err = moderation_model.HasPriorRemoval(ctx, 42, 0)
	require.NoError(t, err)
	assert.False(t, removedBefore, "an overturned removal doesn't count")
	_, err = db.GetEngine(ctx).ID(closed.ID).Cols("resolution").Update(&moderation_model.Case{})
	require.NoError(t, err)

	require.NoError(t, moderation_model.InsertCase(ctx, &moderation_model.Case{
		IssueID: open.ID, Kind: moderation_model.CaseKindArticle, TargetRepoID: 42, TargetUserID: 2,
		SectionAnchor: "history", Reason: doxxing,
	}))
	c, err = moderation_model.FindOpenCase(ctx, 42, "history", doxxing)
	require.NoError(t, err)
	require.NotNil(t, c)
	assert.Equal(t, open.ID, c.IssueID)
	assert.Equal(t, "kind/article", c.Kind.LabelName())
	for _, other := range []struct {
		section string
		reason  moderation_model.Reason
	}{{"history", moderation_model.ReasonNoSource}, {moderation_model.SectionWholeArticle, doxxing}, {moderation_model.SectionIntro, doxxing}} {
		c, err = moderation_model.FindOpenCase(ctx, 42, other.section, other.reason)
		require.NoError(t, err)
		assert.Nil(t, c, "another part or reason is another case: %q %s", other.section, other.reason)
	}
	all, err := moderation_model.FindOpenCasesByTargetRepo(ctx, 42)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, open.ID, all[0].IssueID)
	t.Run("OnlyInTheCurrentCasesRepo", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Moderation.Repo, "repo2")()
		c, err := moderation_model.FindOpenCase(ctx, 42, "history", doxxing)
		require.NoError(t, err)
		assert.Nil(t, c, "a case left in the previous cases repository isn't reused")
		all, err := moderation_model.FindOpenCasesByTargetRepo(ctx, 42)
		require.NoError(t, err)
		assert.Empty(t, all)
	})

	require.NoError(t, moderation_model.SetCasePart(ctx, open.ID, moderation_model.SectionIntro, ""))
	c, err = moderation_model.FindOpenCase(ctx, 42, moderation_model.SectionIntro, doxxing)
	require.NoError(t, err)
	require.NotNil(t, c, "Change part moves the case")

	got, err := moderation_model.GetCase(ctx, open.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(42), got.TargetRepoID)
	got, err = moderation_model.GetCase(ctx, 999)
	require.NoError(t, err)
	assert.Nil(t, got)

	// submissions: the client token is unique per reporter
	sub := &moderation_model.Submission{ReporterID: 4, ClientToken: "0b7a6b54-0d5f-4c1e-8f5e-2a1f3c4d5e6f", TargetRepoID: 42, AnchorStatus: moderation_model.AnchorWhole}
	require.NoError(t, moderation_model.InsertSubmission(ctx, sub))
	require.Error(t, moderation_model.InsertSubmission(ctx, &moderation_model.Submission{ReporterID: 4, ClientToken: sub.ClientToken, TargetRepoID: 42}))
	require.NoError(t, moderation_model.InsertSubmission(ctx, &moderation_model.Submission{ReporterID: 5, ClientToken: sub.ClientToken, TargetRepoID: 42}))

	byToken, err := moderation_model.GetSubmissionByToken(ctx, 4, sub.ClientToken)
	require.NoError(t, err)
	assert.Equal(t, sub.ID, byToken.ID)
	byToken, err = moderation_model.GetSubmissionByToken(ctx, 2, sub.ClientToken)
	require.NoError(t, err)
	assert.Nil(t, byToken, "another reporter's token returns nothing")

	// reports
	require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{IssueID: 2, SubmissionID: sub.ID, CaseIssueID: open.ID, ReporterID: 4, Reason: moderation_model.ReasonDoxxing}))
	require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{IssueID: 3, SubmissionID: sub.ID, CaseIssueID: open.ID, ReporterID: 4, Reason: moderation_model.ReasonNoSource}))
	reports, err := moderation_model.FindReportsBySubmission(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, reports, 2)
	assert.Equal(t, moderation_model.VerdictPending, reports[0].Verdict)

	subs, err := moderation_model.FindSubmissionsByCase(ctx, open.ID)
	require.NoError(t, err)
	require.Len(t, subs, 1, "found through the case's reports")
	assert.Equal(t, sub.ID, subs[0].ID)

	n, err := moderation_model.CountCaseSubmissions(ctx, open.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n, "the submission without reports isn't counted")

	// a merge moves the reports
	require.NoError(t, moderation_model.MoveReports(ctx, open.ID, 77))
	moved, err := moderation_model.FindReportsByCase(ctx, 77)
	require.NoError(t, err)
	assert.Len(t, moved, 2)
	require.NoError(t, moderation_model.MoveReports(ctx, 77, open.ID))
	require.NoError(t, moderation_model.MarkMerged(ctx, closed.ID, open.ID))
	got, err = moderation_model.GetCase(ctx, closed.ID)
	require.NoError(t, err)
	assert.Equal(t, moderation_model.ResolutionMerged, got.Resolution)
	assert.Equal(t, open.ID, got.MergedIntoIssueID)

	pending, err := moderation_model.FindPendingSubmissionsForReason(ctx, open.ID, 4, moderation_model.ReasonDoxxing)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, sub.ID, pending[0].ID)
	pending, err = moderation_model.FindPendingSubmissionsForReason(ctx, open.ID, 4, moderation_model.ReasonSomethingElse)
	require.NoError(t, err)
	assert.Empty(t, pending)

	// audit
	require.NoError(t, moderation_model.InsertAudit(ctx, &moderation_model.Audit{ActorID: 4, ActorRole: moderation_model.ActorUser, Action: moderation_model.AuditReportFiled, CaseIssueID: open.ID, TargetRepoID: 42, TargetUserID: 2}))
	entries, err := moderation_model.FindAuditByCase(ctx, open.ID)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.NotZero(t, entries[0].CreatedUnix)
}

func TestCaseDecisionsMatchLabels(t *testing.T) {
	for _, d := range []string{moderation_model.DecisionDismissed, moderation_model.DecisionResolved, moderation_model.DecisionSourcesRequested, moderation_model.DecisionRemoved, moderation_model.DecisionEscalated} {
		found := false
		for _, l := range moderation_model.CoreLabels() {
			found = found || l.Name == "decision/"+d
		}
		assert.True(t, found, "decision %q has a label", d)
	}
	for _, r := range []string{moderation_model.ResolutionMerged, moderation_model.ResolutionArticleRemoved, moderation_model.ResolutionOverturned} {
		found := false
		for _, l := range moderation_model.CoreLabels() {
			found = found || l.Name == "resolution/"+r
		}
		assert.True(t, found, "resolution %q has a label", r)
	}
}

func TestCaseWaitAndReopen(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	require.NoError(t, moderation_model.InsertCase(ctx, &moderation_model.Case{IssueID: 1, Kind: moderation_model.CaseKindArticle, TargetRepoID: 1, AssignedUnix: 100}))
	require.NoError(t, moderation_model.StartWaiting(ctx, 1, moderation_model.WaitingOnAdmin))
	c, err := moderation_model.GetCase(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, moderation_model.WaitingOnAdmin, c.WaitingOn)
	assert.Equal(t, timeutil.TimeStamp(100), c.AssignedUnix, "starting the wait keeps the timer")

	require.NoError(t, moderation_model.ReturnToModerator(ctx, 1, moderation_model.AttentionAdminDecided, 900))
	c, err = moderation_model.GetCase(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, c.WaitingOn)
	assert.Equal(t, moderation_model.AttentionAdminDecided, c.Attention)
	assert.Equal(t, timeutil.TimeStamp(900), c.AssignedUnix, "coming back restarts the 48h timer")

	// waiting again (another Request sources) clears the earlier attention
	require.NoError(t, moderation_model.StartWaiting(ctx, 1, moderation_model.WaitingOnOwner))
	c, err = moderation_model.GetCase(ctx, 1)
	require.NoError(t, err)
	assert.Equal(t, moderation_model.WaitingOnOwner, c.WaitingOn)
	assert.Empty(t, c.Attention)

	require.NoError(t, moderation_model.ReturnToModerator(ctx, 1, moderation_model.AttentionNeedsReply, 1000))
	require.NoError(t, moderation_model.ClearAttention(ctx, 1))
	c, err = moderation_model.GetCase(ctx, 1)
	require.NoError(t, err)
	assert.Empty(t, c.Attention)
	assert.Equal(t, timeutil.TimeStamp(1000), c.AssignedUnix)

	assert.False(t, (&moderation_model.Case{DecidedUnix: 10}).IsReexamining())
	assert.True(t, (&moderation_model.Case{DecidedUnix: 10, ReopenedUnix: 20}).IsReexamining())
	assert.False(t, (&moderation_model.Case{DecidedUnix: 30, ReopenedUnix: 20}).IsReexamining(), "decided again after the reopen")

	// SetDecision and MarkReopened keep the order when all happens in the same second
	const now = timeutil.TimeStamp(2000)
	saved := func() *moderation_model.Case {
		t.Helper()
		got, err := moderation_model.GetCase(ctx, 1)
		require.NoError(t, err)
		assert.Equal(t, [2]timeutil.TimeStamp{got.DecidedUnix, got.ReopenedUnix}, [2]timeutil.TimeStamp{c.DecidedUnix, c.ReopenedUnix}, "the given case is updated too")
		return got
	}
	decide := func(at timeutil.TimeStamp) {
		t.Helper()
		require.NoError(t, moderation_model.SetDecision(ctx, c, moderation_model.DecisionDismissed, "", "Sourced.", 2, at))
	}
	decide(now)
	assert.Equal(t, now, saved().DecidedUnix, "never reopened: the time it is")
	for i := range 2 {
		require.NoError(t, moderation_model.MarkReopened(ctx, c, now))
		got := saved()
		assert.True(t, got.IsReexamining(), "reopened in the decision's second")
		assert.Equal(t, i+1, got.ReopenedCount)
		decide(now)
		assert.False(t, saved().IsReexamining(), "decided again in the reopen's second")
	}
	// later, the time it is
	require.NoError(t, moderation_model.MarkReopened(ctx, c, 3000))
	assert.Equal(t, timeutil.TimeStamp(3000), saved().ReopenedUnix)
	decide(4000)
	got := saved()
	assert.Equal(t, timeutil.TimeStamp(4000), got.DecidedUnix)
	assert.Equal(t, "Sourced.", got.ReporterNote)
	assert.Equal(t, int64(2), got.DecidedBy)
}

func TestCountReportsByReporter(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	filed, upheld, err := moderation_model.CountReportsByReporter(ctx, 4)
	require.NoError(t, err)
	assert.Equal(t, [2]int64{0, 0}, [2]int64{filed, upheld}, "no report yet")

	// one per reason: a submission with two reasons counts 2
	for i, r := range []struct {
		reporter int64
		verdict  moderation_model.Verdict
	}{
		{4, moderation_model.VerdictPending},
		{4, moderation_model.VerdictUpheld},
		{4, moderation_model.VerdictDismissed},
		{4, moderation_model.VerdictUpheld},
		{5, moderation_model.VerdictUpheld}, // another reader's
	} {
		require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{
			IssueID: int64(9001 + i), SubmissionID: int64(1 + i/2), CaseIssueID: 1, ReporterID: r.reporter,
			Reason: moderation_model.ReasonNoSource, Verdict: r.verdict,
		}))
	}
	filed, upheld, err = moderation_model.CountReportsByReporter(ctx, 4)
	require.NoError(t, err)
	assert.Equal(t, [2]int64{4, 2}, [2]int64{filed, upheld})
	filed, upheld, err = moderation_model.CountReportsByReporter(ctx, 5)
	require.NoError(t, err)
	assert.Equal(t, [2]int64{1, 1}, [2]int64{filed, upheld})
	filed, upheld, err = moderation_model.CountReportsByReporter(ctx, 0)
	require.NoError(t, err)
	assert.Equal(t, [2]int64{0, 0}, [2]int64{filed, upheld})
}

func TestCaseRecordCounts(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	// Fixture issues stand for case issues; 1 to 3 are closed here. Repository 1 is user2's.
	_, err := db.Exec(ctx, "UPDATE issue SET is_closed = ? WHERE id IN (1, 2, 3)", true)
	require.NoError(t, err)
	article := func(id int64, decision, resolution string) *moderation_model.Case {
		return &moderation_model.Case{
			IssueID: id, Kind: moderation_model.CaseKindArticle, TargetRepoID: 1,
			Reason: moderation_model.ReasonNoSource, Decision: decision, Resolution: resolution,
		}
	}
	for _, c := range []*moderation_model.Case{
		article(1, moderation_model.DecisionRemoved, ""),
		article(2, moderation_model.DecisionRemoved, moderation_model.ResolutionOverturned),
		article(3, moderation_model.DecisionResolved, ""),
		article(4, "", moderation_model.ResolutionMerged), // closed (fixture)
		article(6, moderation_model.DecisionRemoved, ""),  // open
		// closed (fixture): a case about user2 themselves
		{IssueID: 5, Kind: moderation_model.CaseKindUser, TargetUserID: 2, Decision: moderation_model.DecisionRemoved},
	} {
		require.NoError(t, moderation_model.InsertCase(ctx, c))
	}

	n, err := moderation_model.CountUpheldViolations(ctx, 2)
	require.NoError(t, err)
	assert.EqualValues(t, 2, n, "the closed removal on their article and the one about them; not the overturned, resolved or open ones")
	n, err = moderation_model.CountUpheldViolations(ctx, 4)
	require.NoError(t, err)
	assert.Zero(t, n)

	n, err = moderation_model.CountEarlierCases(ctx, 1, 6)
	require.NoError(t, err)
	assert.EqualValues(t, 3, n, "closed cases 1 to 3; not the merged or the open one")
	n, err = moderation_model.CountEarlierCases(ctx, 1, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 2, n, "not the case itself")
}
