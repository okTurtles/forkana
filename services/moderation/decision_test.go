// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"strings"
	"sync"
	"testing"
	"time"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/test"
	"code.gitea.io/gitea/modules/timeutil"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addReasonIssues files real reports on a case: a reason issue each, which the case is blocked
// by, as SubmitReport links them. It returns the reason issues, in the reporters' order.
func addReasonIssues(t *testing.T, casesRepo *repo_model.Repository, caseIssue *issues_model.Issue, reason moderation_model.Reason, reporters []int64, held bool) []*issues_model.Issue {
	t.Helper()
	out := make([]*issues_model.Issue, 0, len(reporters))
	for _, reporterID := range reporters {
		issue, _ := addReport(t, casesRepo, caseIssue, reason, reporterID, &moderation_model.Submission{}, held)
		out = append(out, issue)
	}
	return out
}

// addReport files one real report on a case, from a submission with the given anchor (a
// whole-article one when sub is empty). It returns the reason issue and the submission.
func addReport(t *testing.T, casesRepo *repo_model.Repository, caseIssue *issues_model.Issue, reason moderation_model.Reason, reporterID int64, sub *moderation_model.Submission, held bool) (*issues_model.Issue, *moderation_model.Submission) {
	t.Helper()
	ctx := t.Context()
	reporter := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: reporterID})
	issue := &issues_model.Issue{RepoID: casesRepo.ID, Repo: casesRepo, Title: "report", PosterID: reporterID, Poster: reporter, Content: "It's wrong."}
	require.NoError(t, issues_model.NewIssue(ctx, casesRepo, issue, nil, nil))
	sub.ReporterID, sub.ClientToken, sub.TargetRepoID = reporterID, uuid.NewString(), 1
	require.NoError(t, moderation_model.InsertSubmission(ctx, sub))
	require.NoError(t, moderation_model.InsertReport(ctx, &moderation_model.Report{
		IssueID: issue.ID, SubmissionID: sub.ID, CaseIssueID: caseIssue.ID, ReporterID: reporterID, Reason: reason, OnHold: held,
	}))
	require.NoError(t, issues_model.CreateIssueDependency(ctx, reporter, caseIssue, issue))
	return issue, sub
}

// exactSub is a submission on an exact passage of the section "career".
func exactSub(start int64, quote string) *moderation_model.Submission {
	return &moderation_model.Submission{AnchorStatus: moderation_model.AnchorExact, CommitSHA: "abc", SourceStart: start, SourceEnd: start + 10, Quote: quote, SectionAnchor: "career"}
}

func flaggedBlocksOf(t *testing.T, caseIssueID int64) []moderation_model.FlaggedBlock {
	t.Helper()
	blocks, err := moderation_model.ParseFlaggedBlocks(getCase(t, caseIssueID).FlaggedBlocks)
	require.NoError(t, err)
	return blocks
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

	t.Run("RequestSources", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "s", repo: 1, section: "career", reason: spam, created: 3, assignee: m.ID, assigned: 40, attention: moderation_model.AttentionNeedsReply},
			{name: "other", repo: 1, section: "early-life", reason: spam, created: 3},
		})
		caseIssue := c["s"]
		p1Issue, p1 := addReport(t, f.casesRepo, caseIssue, spam, 8, exactSub(200, "late quote"), false)
		_, p2 := addReport(t, f.casesRepo, caseIssue, spam, 9, &moderation_model.Submission{AnchorStatus: moderation_model.AnchorQuoteOnly, Quote: "a table", SectionAnchor: "career"}, false)
		wIssue, w := addReport(t, f.casesRepo, caseIssue, spam, 10, &moderation_model.Submission{}, false)
		_, held := addReport(t, f.casesRepo, caseIssue, spam, 11, exactSub(100, "held"), true)
		_, elsewhere := addReport(t, f.casesRepo, c["other"], spam, 8, exactSub(50, "other"), false)
		before := getCase(t, caseIssue.ID).AssignedUnix
		today := time.Now().In(setting.DefaultUILocation)
		req := func(passages []int64, deadline timeutil.TimeStamp) DecisionInput {
			return DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Please add sources.", Passages: passages, Deadline: deadline}
		}

		// the choices, before any decision
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID})
		view, err := BuildCaseView(ctx, m, issue, getCase(t, caseIssue.ID))
		require.NoError(t, err)
		require.Len(t, view.Decision.Passages, 2, "the passages, held and whole-article reports left out")
		assert.Equal(t, p2.ID, view.Decision.Passages[0].SubmissionID, "article order")
		assert.Equal(t, p1.ID, view.Decision.Passages[1].SubmissionID)
		assert.Equal(t, "late quote", view.Decision.Passages[1].Quote)
		assert.Equal(t, 1, view.Decision.Passages[1].Reports)

		for name, tc := range map[string]struct {
			in   DecisionInput
			want error
		}{
			"NoPassage":      {in: req(nil, 0), want: ErrBadPassages},
			"HeldPassage":    {in: req([]int64{p1.ID, held.ID}, 0), want: ErrBadPassages},
			"OtherCase":      {in: req([]int64{elsewhere.ID}, 0), want: ErrBadPassages},
			"DeadlineToday":  {in: req([]int64{p1.ID}, timeutil.TimeStamp(endOfDay(today).Unix())), want: ErrBadDeadline},
			"DeadlineTooFar": {in: req([]int64{p1.ID}, timeutil.TimeStamp(endOfDay(today.AddDate(0, 0, MaxDeadlineDays+1)).Unix())), want: ErrBadDeadline},
			"NotADate":       {in: req([]int64{p1.ID}, InvalidDeadline), want: ErrBadDeadline},
			"NoOwnerNote":    {in: DecisionInput{Decision: moderation_model.DecisionSourcesRequested, Passages: []int64{p1.ID}}, want: ErrOwnerNoteRequired},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := ApplyDecision(ctx, m, caseIssue.ID, tc.in)
				require.ErrorIs(t, err, tc.want)
				assert.Empty(t, decisionComments(t, caseIssue.ID))
				assert.Empty(t, getCase(t, caseIssue.ID).FlaggedBlocks)
				assert.Zero(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}).DeadlineUnix)
			})
		}

		res, err := ApplyDecision(ctx, m, caseIssue.ID, req([]int64{p1.ID, w.ID, p1.ID}, 0))
		require.NoError(t, err)
		assert.False(t, res.Closed)
		assert.Empty(t, res.ReportIssueIDs)
		assert.Equal(t, 1, res.Mine, "the moderator keeps it")

		got := getCase(t, caseIssue.ID)
		assert.Equal(t, moderation_model.DecisionSourcesRequested, got.Decision)
		assert.Equal(t, moderation_model.WaitingOnOwner, got.WaitingOn)
		assert.Empty(t, got.Attention)
		assert.Greater(t, got.AssignedUnix, before, "the timer restarts")
		assert.False(t, isClosed(t, caseIssue.ID))
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, caseIssue.ID))
		for _, r := range reportsOf(t, caseIssue.ID) {
			assert.Equal(t, moderation_model.VerdictPending, r.Verdict, "the verdicts wait for the next decision")
		}
		assert.False(t, isClosed(t, p1Issue.ID))
		assert.Equal(t, []moderation_model.FlaggedBlock{
			{SubmissionID: w.ID, SectionAnchor: "career"},
			{SubmissionID: p1.ID, SourceStart: 200, SourceEnd: 210, Quote: "late quote", SectionAnchor: "career"},
		}, flaggedBlocksOf(t, caseIssue.ID), "a whole-article report flags the case's part; article order; no repeat")
		deadline := DefaultDeadline(time.Now())
		assert.EqualValues(t, deadline.Unix(), unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}).DeadlineUnix)
		assert.Contains(t, labelNames(t, caseIssue.ID), moderation_model.LabelDecisionSourcesRequested)
		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 1)
		meta := comments[0].CommentMetaData.ModerationDecision
		assert.Equal(t, deadline.Format(time.DateOnly), meta.Deadline)
		assert.Equal(t, 2, meta.FlaggedCount)
		audit := auditOf(t, caseIssue.ID)
		require.Len(t, audit, 1)
		assert.Equal(t, moderation_model.AuditDecided, audit[0].Action)
		assert.Equal(t, moderation_model.DecisionSourcesRequested, audit[0].Summary)

		// once
		issue = unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID})
		view, err = BuildCaseView(ctx, m, issue, getCase(t, caseIssue.ID))
		require.NoError(t, err)
		assert.NotContains(t, view.Decision.Choices, moderation_model.DecisionSourcesRequested)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, req([]int64{p1.ID}, 0))
		require.ErrorIs(t, err, ErrAlreadyRequested)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, req([]int64{held.ID}, 0))
		require.ErrorIs(t, err, ErrBadPassages, "the fields first")

		// the owner added them
		res, err = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Thanks."})
		require.NoError(t, err)
		assert.Len(t, res.ReportIssueIDs, 3)
		got = getCase(t, caseIssue.ID)
		assert.Equal(t, moderation_model.ResolutionSourcesAdded, got.Resolution)
		assert.Empty(t, got.WaitingOn)
		assert.Contains(t, labelNames(t, caseIssue.ID), moderation_model.LabelResolutionSourcesAdded)
		assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, caseIssue.ID)[wIssue.ID].Verdict)
	})

	t.Run("RequestSourcesOnAPart", func(t *testing.T) {
		// A case with no reported passage flags its part.
		f.reset(t)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "p", repo: 1, section: moderation_model.SectionIntro, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["p"]
		addReport(t, f.casesRepo, caseIssue, spam, 8, &moderation_model.Submission{AnchorStatus: moderation_model.AnchorSection, SectionAnchor: moderation_model.SectionIntro}, false)
		deadline := timeutil.TimeStamp(endOfDay(time.Now().In(setting.DefaultUILocation).AddDate(0, 0, MaxDeadlineDays)).Unix())
		_, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Source it.", Deadline: deadline})
		require.NoError(t, err)
		assert.Equal(t, []moderation_model.FlaggedBlock{{SectionAnchor: moderation_model.SectionIntro}}, flaggedBlocksOf(t, caseIssue.ID))
		assert.Equal(t, deadline, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}).DeadlineUnix, "90 days is allowed")
	})

	t.Run("AdminDecidedRequestSources", func(t *testing.T) {
		f.reset(t)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{
			name: "a", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 40,
			needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, decision: moderation_model.DecisionEscalated,
		}})["a"]
		addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)
		before := getCase(t, caseIssue.ID).AssignedUnix

		res, err := ApplyDecision(ctx, admin, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Please source it."})
		require.NoError(t, err)
		assert.False(t, res.Closed)
		got := getCase(t, caseIssue.ID)
		assert.False(t, got.NeedsAdmin)
		assert.Equal(t, moderation_model.AttentionAdminDecided, got.Attention)
		assert.Empty(t, got.WaitingOn, "back with its moderator, who sees it first")
		assert.Greater(t, got.AssignedUnix, before)
		assert.Equal(t, moderation_model.DecisionSourcesRequested, got.Decision)
		assert.Equal(t, []int64{m.ID}, assigneeIDs(t, caseIssue.ID), "the moderator still holds it")
		assert.NotContains(t, labelNames(t, caseIssue.ID), moderation_model.LabelStatusNeedsAdmin)
		audit := auditOf(t, caseIssue.ID)
		require.Len(t, audit, 2)
		assert.Equal(t, moderation_model.AuditDecided, audit[0].Action)
		assert.Equal(t, moderation_model.AuditReturnedToModerator, audit[1].Action)
		assert.Equal(t, moderation_model.AttentionAdminDecided, audit[1].Summary)
		assert.Equal(t, moderation_model.ActorAdmin, audit[1].ActorRole)
	})

	t.Run("RequestedThenEscalated", func(t *testing.T) {
		// Request sources, then Escalate: the site admin can't request them again, and Resolved
		// still ends the case as sources-added.
		f.reset(t)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "r", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["r"]
		addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)
		_, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Please source it."})
		require.NoError(t, err)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionEscalated})
		require.NoError(t, err)

		view, err := BuildCaseView(ctx, admin, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}), getCase(t, caseIssue.ID))
		require.NoError(t, err)
		require.True(t, view.Decision.CanDecide)
		assert.NotContains(t, view.Decision.Choices, moderation_model.DecisionSourcesRequested)
		_, err = ApplyDecision(ctx, admin, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "Again."})
		require.ErrorIs(t, err, ErrAlreadyRequested)

		_, err = ApplyDecision(ctx, admin, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Sourced."})
		require.NoError(t, err)
		assert.Equal(t, moderation_model.ResolutionSourcesAdded, getCase(t, caseIssue.ID).Resolution)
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
	assert.Equal(t, []string{moderation_model.DecisionDismissed, moderation_model.DecisionResolved, moderation_model.DecisionSourcesRequested, moderation_model.DecisionRemoved, moderation_model.DecisionEscalated}, d.Choices)
	assert.Equal(t, DefaultDeadline(time.Now()).Format(time.DateOnly), d.DefaultDeadline)
	assert.Equal(t, deadlineIn(time.Now(), MinDeadlineDays).Format(time.DateOnly), d.MinDeadline)
	assert.Equal(t, deadlineIn(time.Now(), MaxDeadlineDays).Format(time.DateOnly), d.MaxDeadline)
	assert.Nil(t, d.Current)
	d = build(t, f.o, "held")
	assert.False(t, d.CanDecide, "another moderator")
	assert.Empty(t, d.Choices)
	assert.False(t, build(t, f.admin, "held").CanDecide, "an admin, on a case that isn't escalated")

	assert.False(t, build(t, f.m, "esc").CanDecide, "the holder of an escalated case")
	d = build(t, f.admin, "esc")
	assert.True(t, d.CanDecide, "a site admin, on an escalated case")
	assert.Equal(t, []string{moderation_model.DecisionDismissed, moderation_model.DecisionResolved, moderation_model.DecisionSourcesRequested, moderation_model.DecisionRemoved}, d.Choices, "an admin can't escalate")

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

func TestSourcesRequested(t *testing.T) {
	decided := func(summary string) *moderation_model.Audit {
		return &moderation_model.Audit{Action: moderation_model.AuditDecided, Summary: summary}
	}
	escalated := &moderation_model.Audit{Action: moderation_model.AuditEscalated}
	reopened := &moderation_model.Audit{Action: moderation_model.AuditReopened}
	for name, tc := range map[string]struct {
		decision string
		audit    []*moderation_model.Audit
		want     bool
	}{
		"Undecided":            {decision: "", want: false},
		"Requested":            {decision: moderation_model.DecisionSourcesRequested, want: true},
		"Escalated":            {decision: moderation_model.DecisionEscalated, audit: []*moderation_model.Audit{escalated}, want: false},
		"RequestedEscalated":   {decision: moderation_model.DecisionEscalated, audit: []*moderation_model.Audit{decided(moderation_model.DecisionSourcesRequested), escalated}, want: true},
		"BeforeTheReopen":      {decision: moderation_model.DecisionEscalated, audit: []*moderation_model.Audit{decided(moderation_model.DecisionSourcesRequested), decided("1 upheld"), reopened, escalated}, want: false},
		"ClosedSinceRequest":   {decision: moderation_model.DecisionEscalated, audit: []*moderation_model.Audit{decided(moderation_model.DecisionSourcesRequested), decided("1 upheld"), escalated}, want: false},
		"ReopenedNotEscalated": {decision: moderation_model.DecisionResolved, audit: []*moderation_model.Audit{decided(moderation_model.DecisionSourcesRequested), decided("1 upheld"), reopened}, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, sourcesRequested(&moderation_model.Case{Decision: tc.decision}, tc.audit))
		})
	}
}

// TestDeadlineBounds checks the dates the decision box offers are those checkDeadline takes,
// counted in DEFAULT_UI_LOCATION and not in the server's or the browser's time zone.
func TestDeadlineBounds(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name          string
		offset        int // hours from UTC
		first, latest string
	}{
		{"SameDay", 0, "2026-12-21", "2027-03-20"},
		{"AlreadyTomorrow", 14, "2026-12-22", "2027-03-21"},
		{"StillYesterday", -13, "2026-12-20", "2027-03-19"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc := time.FixedZone(tc.name, tc.offset*60*60)
			defer test.MockVariableValue(&setting.DefaultUILocation, loc)()
			first, latest := deadlineIn(now, MinDeadlineDays), deadlineIn(now, MaxDeadlineDays)
			assert.Equal(t, tc.first, first.Format(time.DateOnly))
			assert.Equal(t, tc.latest, latest.Format(time.DateOnly))

			for _, ok := range []time.Time{first, latest} {
				got, err := checkDeadline(timeutil.TimeStamp(ok.Unix()), now)
				require.NoError(t, err)
				assert.Equal(t, ok.Unix(), int64(got))
			}
			for _, refused := range []time.Time{first.AddDate(0, 0, -1), latest.AddDate(0, 0, 1)} {
				_, err := checkDeadline(timeutil.TimeStamp(refused.Unix()), now)
				require.ErrorIs(t, err, ErrBadDeadline)
			}
		})
	}
}
