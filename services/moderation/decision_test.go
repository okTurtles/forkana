// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"strings"
	"sync"
	"testing"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addReasonIssues files real reports on a case: a reason issue each, which the case is blocked
// by, as SubmitReport links them. It returns the reason issues, in the reporters' order.
func addReasonIssues(t *testing.T, casesRepo *repo_model.Repository, caseIssue *issues_model.Issue, reason moderation_model.Reason, reporters []int64, held bool) []*issues_model.Issue {
	t.Helper()
	ctx := t.Context()
	out := make([]*issues_model.Issue, 0, len(reporters))
	for _, reporterID := range reporters {
		reporter := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: reporterID})
		issue := &issues_model.Issue{RepoID: casesRepo.ID, Repo: casesRepo, Title: "report", PosterID: reporterID, Poster: reporter, Content: "It's wrong."}
		require.NoError(t, issues_model.NewIssue(ctx, casesRepo, issue, nil, nil))
		sub := &moderation_model.Submission{ReporterID: reporterID, ClientToken: uuid.NewString(), TargetRepoID: 1}
		require.NoError(t, moderation_model.InsertSubmission(ctx, sub))
		require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{
			IssueID: issue.ID, SubmissionID: sub.ID, CaseIssueID: caseIssue.ID, ReporterID: reporterID, Reason: reason, OnHold: held,
		}))
		require.NoError(t, issues_model.CreateIssueDependency(ctx, reporter, caseIssue, issue))
		out = append(out, issue)
	}
	return out
}

func labelNames(t *testing.T, issueID int64) []string {
	t.Helper()
	labels, err := issues_model.GetLabelsByIssueID(t.Context(), issueID)
	require.NoError(t, err)
	names := make([]string, len(labels))
	for i, l := range labels {
		names[i] = l.Name
	}
	return names
}

func decisionComments(t *testing.T, issueID int64) []*issues_model.Comment {
	t.Helper()
	comments := make([]*issues_model.Comment, 0, 2)
	require.NoError(t, db.GetEngine(t.Context()).
		Where("issue_id = ? AND type = ?", issueID, issues_model.CommentTypeModerationDecision).
		Asc("id").Find(&comments))
	return comments
}

func reportsOf(t *testing.T, caseIssueID int64) map[int64]*moderation_model.Report {
	t.Helper()
	reports, err := moderation_model.FindReportsByCase(t.Context(), caseIssueID)
	require.NoError(t, err)
	byIssue := make(map[int64]*moderation_model.Report, len(reports))
	for _, r := range reports {
		byIssue[r.IssueID] = r
	}
	return byIssue
}

func isClosed(t *testing.T, issueID int64) bool {
	t.Helper()
	return unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: issueID}).IsClosed
}

func TestApplyDecision(t *testing.T) {
	f := setupAssignTest(t, "decision-moderation", "decision-cases")
	ctx := t.Context()
	m, o, admin := f.m, f.o, f.admin
	spam := moderation_model.ReasonOffTopicOrSpam

	t.Run("Dismissed", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "d", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1, attention: moderation_model.AttentionNeedsReply}})
		caseIssue := c["d"]
		reasons := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8, 9}, false)
		held := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{10}, true)[0]

		res, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{
			Decision:     moderation_model.DecisionDismissed,
			OwnerNote:    "  Nothing to change.  ",
			ReporterNote: "The section is on topic.",
		})
		require.NoError(t, err)
		assert.True(t, res.Closed)
		assert.ElementsMatch(t, []int64{reasons[0].ID, reasons[1].ID}, res.ReportIssueIDs)
		assert.Empty(t, res.ClosedCases)
		assert.Equal(t, 0, res.Mine, "a closed case no longer counts")

		reports := reportsOf(t, caseIssue.ID)
		for _, r := range reasons {
			assert.Equal(t, moderation_model.VerdictDismissed, reports[r.ID].Verdict)
			assert.Equal(t, m.ID, reports[r.ID].VerdictBy)
			assert.NotZero(t, reports[r.ID].VerdictUnix)
			assert.True(t, isClosed(t, r.ID), "the reason issue closes")
			assert.Contains(t, labelNames(t, r.ID), moderation_model.LabelOutcomeDismissed)
		}
		assert.Equal(t, moderation_model.VerdictPending, reports[held.ID].Verdict, "a held report waits")
		assert.False(t, isClosed(t, held.ID))
		assert.NotContains(t, labelNames(t, held.ID), moderation_model.LabelOutcomeDismissed)

		assert.True(t, isClosed(t, caseIssue.ID))
		assert.Contains(t, labelNames(t, caseIssue.ID), moderation_model.LabelDecisionDismissed)
		got := getCase(t, caseIssue.ID)
		assert.Equal(t, moderation_model.DecisionDismissed, got.Decision)
		assert.Equal(t, "The section is on topic.", got.ReporterNote)
		assert.Equal(t, m.ID, got.DecidedBy)
		assert.NotZero(t, got.DecidedUnix)
		assert.Empty(t, got.Attention, "the decision clears the attention")
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, caseIssue.ID), "the holder stays, for the history")

		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 1)
		assert.Equal(t, "Nothing to change.", comments[0].Content, "the owner note, trimmed")
		require.NotNil(t, comments[0].CommentMetaData)
		require.NotNil(t, comments[0].CommentMetaData.ModerationDecision)
		assert.Equal(t, moderation_model.DecisionDismissed, comments[0].CommentMetaData.ModerationDecision.Decision)
		assert.Equal(t, "The section is on topic.", comments[0].CommentMetaData.ModerationDecision.ReporterNote)

		audit := auditOf(t, caseIssue.ID)
		require.Len(t, audit, 1)
		assert.Equal(t, moderation_model.AuditDecided, audit[0].Action)
		assert.Equal(t, "2 dismissed", audit[0].Summary)
		assert.Equal(t, comments[0].ID, audit[0].CommentID)
		assert.Equal(t, moderation_model.ActorModerator, audit[0].ActorRole)
		assert.NotContains(t, audit[0].Summary, "topic", "no note in the audit log")
	})

	t.Run("Resolved", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "r", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1}})
		caseIssue := c["r"]
		reason := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)[0]

		// the reporter note is optional
		res, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Thanks for the fix."})
		require.NoError(t, err)
		assert.True(t, res.Closed)
		assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, caseIssue.ID)[reason.ID].Verdict)
		assert.Contains(t, labelNames(t, reason.ID), moderation_model.LabelOutcomeUpheld)
		assert.Contains(t, labelNames(t, caseIssue.ID), moderation_model.LabelDecisionResolved)
		assert.Equal(t, "1 upheld", auditOf(t, caseIssue.ID)[0].Summary)
		assert.Empty(t, getCase(t, caseIssue.ID).ReporterNote)
	})

	t.Run("RefusalsWriteNothing", func(t *testing.T) {
		ok := DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed."}
		for name, tc := range map[string]struct {
			spec      queueCase
			doer      *user_model.User
			in        DecisionInput
			reporters []int64
			want      error
		}{
			"NoOwnerNote":       {doer: m, in: DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "  "}, want: ErrOwnerNoteRequired},
			"NoReporterNote":    {doer: m, in: DecisionInput{Decision: moderation_model.DecisionDismissed, OwnerNote: "Fine."}, want: ErrReporterNoteRequired},
			"NoteTooLong":       {doer: m, in: DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: strings.Repeat("é", MaxNoteLength+1)}, want: ErrNoteTooLong},
			"NotYetDecision":    {doer: m, in: DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Gone."}, want: ErrBadDecision},
			"UnknownDecision":   {doer: m, in: DecisionInput{Decision: "banned", OwnerNote: "Gone."}, want: ErrBadDecision},
			"NotYours":          {doer: o, in: ok, want: ErrNotYours},
			"Unassigned":        {spec: queueCase{assignee: -1}, doer: m, in: ok, want: ErrNotYours},
			"OwnCase":           {doer: m, in: ok, reporters: []int64{4}, want: ErrCannotAct},
			"EscalatedNoAdmin":  {spec: queueCase{needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, decision: moderation_model.DecisionEscalated}, doer: m, in: ok, want: ErrCannotAct},
			"AdminEscalates":    {spec: queueCase{needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, decision: moderation_model.DecisionEscalated}, doer: admin, in: DecisionInput{Decision: moderation_model.DecisionEscalated}, want: ErrBadDecision},
			"AdminNotEscalated": {doer: admin, in: ok, want: ErrNotYours},
			// the case's checks come before the fields'
			"ClosedFirst": {spec: queueCase{closed: 1}, doer: m, in: DecisionInput{Decision: moderation_model.DecisionResolved}, want: ErrCaseClosed},
		} {
			t.Run(name, func(t *testing.T) {
				f.reset(t)
				spec := tc.spec
				spec.name, spec.repo, spec.reason, spec.created = "x", 1, spam, 3
				switch spec.assignee {
				case 0:
					spec.assignee, spec.assigned = m.ID, 1
				case -1:
					spec.assignee = 0
				}
				caseIssue := createQueueCases(t, f.casesRepo, []queueCase{spec})["x"]
				reasons := addReasonIssues(t, f.casesRepo, caseIssue, spam, append([]int64{8}, tc.reporters...), false)
				labelsBefore := labelNames(t, caseIssue.ID)

				_, err := ApplyDecision(ctx, tc.doer, caseIssue.ID, tc.in)
				require.ErrorIs(t, err, tc.want)

				assert.Empty(t, decisionComments(t, caseIssue.ID))
				assert.Empty(t, auditOf(t, caseIssue.ID))
				assert.Equal(t, labelsBefore, labelNames(t, caseIssue.ID))
				assert.Equal(t, spec.closed > 0, isClosed(t, caseIssue.ID))
				assert.Equal(t, spec.decision, getCase(t, caseIssue.ID).Decision)
				for _, r := range reasons {
					assert.Equal(t, moderation_model.VerdictPending, reportsOf(t, caseIssue.ID)[r.ID].Verdict)
					assert.False(t, isClosed(t, r.ID))
				}
			})
		}
	})

	t.Run("EscalateThenAdminDecides", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "e", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 40, attention: moderation_model.AttentionNeedsReply}})
		caseIssue := c["e"]
		reason := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)[0]
		before := getCase(t, caseIssue.ID).AssignedUnix

		res, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionEscalated, AdminNote: "Legal question.", OwnerNote: "ignored"})
		require.NoError(t, err)
		assert.False(t, res.Closed)
		assert.Equal(t, 1, res.Mine, "the moderator keeps it")
		assert.Empty(t, res.ReportIssueIDs)

		got := getCase(t, caseIssue.ID)
		assert.True(t, got.NeedsAdmin)
		assert.Equal(t, moderation_model.WaitingOnAdmin, got.WaitingOn)
		assert.Empty(t, got.Attention)
		assert.Equal(t, moderation_model.DecisionEscalated, got.Decision)
		assert.Greater(t, got.AssignedUnix, before, "the timer restarts")
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, caseIssue.ID))
		assert.False(t, isClosed(t, caseIssue.ID))
		assert.Equal(t, moderation_model.VerdictPending, reportsOf(t, caseIssue.ID)[reason.ID].Verdict)
		assert.Subset(t, labelNames(t, caseIssue.ID), []string{moderation_model.LabelDecisionEscalated, moderation_model.LabelStatusNeedsAdmin})
		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 1)
		assert.Empty(t, comments[0].Content, "Escalate has no note to the owner")
		assert.Equal(t, "Legal question.", comments[0].CommentMetaData.ModerationDecision.AdminNote)
		audit := auditOf(t, caseIssue.ID)
		require.Len(t, audit, 1)
		assert.Equal(t, moderation_model.AuditEscalated, audit[0].Action)
		assert.Empty(t, audit[0].Summary)
		assert.Equal(t, comments[0].ID, audit[0].CommentID)

		// now only a site admin acts on it, holder included
		for _, doer := range []*user_model.User{m, o} {
			_, err = ApplyDecision(ctx, doer, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed."})
			require.ErrorIs(t, err, ErrCannotAct)
		}

		// Admin decided: without holding it
		res, err = ApplyDecision(ctx, admin, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed."})
		require.NoError(t, err)
		assert.True(t, res.Closed)
		got = getCase(t, caseIssue.ID)
		assert.False(t, got.NeedsAdmin)
		assert.Empty(t, got.WaitingOn)
		assert.Equal(t, moderation_model.DecisionResolved, got.Decision)
		assert.Equal(t, admin.ID, got.DecidedBy)
		labels := labelNames(t, caseIssue.ID)
		assert.Contains(t, labels, moderation_model.LabelDecisionResolved)
		assert.NotContains(t, labels, moderation_model.LabelDecisionEscalated, "the decision replaces escalated")
		assert.NotContains(t, labels, moderation_model.LabelStatusNeedsAdmin)
		assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, caseIssue.ID)[reason.ID].Verdict)
		assert.Len(t, decisionComments(t, caseIssue.ID), 2, "both decisions stay in the timeline")
		audit = auditOf(t, caseIssue.ID)
		require.Len(t, audit, 2)
		assert.Equal(t, moderation_model.AuditDecided, audit[1].Action)
		assert.Equal(t, moderation_model.ActorAdmin, audit[1].ActorRole)
	})

	t.Run("Race", func(t *testing.T) {
		// The holder's decision sent twice at once: one decision.
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{{name: "race", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1}})
		caseIssue := c["race"]
		addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8, 9}, false)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() {
				_, errs[i] = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed."})
			})
		}
		wg.Wait()
		var ok, closed int
		for _, err := range errs {
			switch {
			case err == nil:
				ok++
			case assert.ErrorIs(t, err, ErrCaseClosed):
				closed++
			}
		}
		assert.Equal(t, 1, ok)
		assert.Equal(t, 1, closed)
		assert.Len(t, decisionComments(t, caseIssue.ID), 1)
		assert.Len(t, auditOf(t, caseIssue.ID), 1)
	})
}

func TestCaseViewDecision(t *testing.T) {
	f := setupAssignTest(t, "decisionview-moderation", "decisionview-cases")
	ctx := t.Context()
	spam := moderation_model.ReasonOffTopicOrSpam
	cases := createQueueCases(t, f.casesRepo, []queueCase{
		{name: "held", repo: 1, reason: spam, created: 3, assignee: f.m.ID, assigned: 1},
		{name: "esc", repo: 3, reason: spam, created: 3, assignee: f.m.ID, assigned: 1, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, decision: moderation_model.DecisionEscalated},
	})
	build := func(t *testing.T, doer *user_model.User, name string) CaseDecision {
		t.Helper()
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: cases[name].ID})
		view, err := BuildCaseView(ctx, doer, issue, getCase(t, issue.ID))
		require.NoError(t, err)
		return view.Decision
	}

	d := build(t, f.m, "held")
	assert.True(t, d.CanDecide, "the holder")
	assert.Equal(t, []string{moderation_model.DecisionDismissed, moderation_model.DecisionResolved, moderation_model.DecisionEscalated}, d.Choices)
	assert.Nil(t, d.Current)
	d = build(t, f.o, "held")
	assert.False(t, d.CanDecide, "another moderator")
	assert.Empty(t, d.Choices)
	assert.False(t, build(t, f.admin, "held").CanDecide, "an admin, on a case that isn't escalated")

	assert.False(t, build(t, f.m, "esc").CanDecide, "the holder of an escalated case")
	d = build(t, f.admin, "esc")
	assert.True(t, d.CanDecide, "a site admin, on an escalated case")
	assert.Equal(t, []string{moderation_model.DecisionDismissed, moderation_model.DecisionResolved}, d.Choices, "an admin can't escalate")

	_, err := ApplyDecision(ctx, f.m, cases["held"].ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed.", ReporterNote: "Thanks."})
	require.NoError(t, err)
	d = build(t, f.m, "held")
	assert.False(t, d.CanDecide, "closed")
	require.NotNil(t, d.Current)
	assert.Equal(t, moderation_model.DecisionResolved, d.Current.Decision)
	assert.Equal(t, f.m.ID, d.Current.By.ID)
	assert.Equal(t, "Fixed.", d.Current.OwnerNote)
	assert.Equal(t, "Thanks.", d.Current.ReporterNote)
}

func TestSetReportVerdicts(t *testing.T) {
	f := setupAssignTest(t, "verdicts-moderation", "verdicts-cases")
	ctx := t.Context()
	spam := moderation_model.ReasonOffTopicOrSpam
	cases := createQueueCases(t, f.casesRepo, []queueCase{
		{name: "a", repo: 1, reason: spam, created: 3},
		{name: "b", repo: 1, section: moderation_model.SectionIntro, reason: spam, created: 3},
	})
	a := addReasonIssues(t, f.casesRepo, cases["a"], spam, []int64{8}, false)[0]
	aHeld := addReasonIssues(t, f.casesRepo, cases["a"], spam, []int64{9}, true)[0]
	b := addReasonIssues(t, f.casesRepo, cases["b"], spam, []int64{8}, false)[0]

	n, err := moderation_model.SetReportVerdicts(ctx, cases["a"].ID, []moderation_model.Verdict{moderation_model.VerdictPending}, moderation_model.VerdictUpheld, f.m.ID, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, cases["a"].ID)[a.ID].Verdict)
	assert.Equal(t, moderation_model.VerdictPending, reportsOf(t, cases["a"].ID)[aHeld.ID].Verdict, "held")
	assert.Equal(t, moderation_model.VerdictPending, reportsOf(t, cases["b"].ID)[b.ID].Verdict, "another case")

	decidable, err := moderation_model.FindDecidableReports(ctx, cases["b"].ID)
	require.NoError(t, err)
	require.Len(t, decidable, 1)
	assert.Equal(t, b.ID, decidable[0].IssueID)
}
