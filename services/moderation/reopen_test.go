// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"strings"
	"testing"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// backdateDecision moves a case's decision a minute back, so a reopen in the same second as the
// decision still comes after it (Case.IsReexamining compares seconds).
func backdateDecision(t *testing.T, caseIssueID int64) {
	t.Helper()
	_, err := db.Exec(t.Context(), "UPDATE moderation_case SET decided_unix = decided_unix - 60 WHERE issue_id = ?", caseIssueID)
	require.NoError(t, err)
}

func TestReopenCase(t *testing.T) {
	f := setupAssignTest(t, "reopen-moderation", "reopen-cases")
	ctx := t.Context()
	m, o, admin := f.m, f.o, f.admin
	spam := moderation_model.ReasonOffTopicOrSpam

	t.Run("Refusals", func(t *testing.T) {
		f.reset(t)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "open", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1},
			{name: "merged", repo: 1, section: "a", reason: spam, created: 3, closed: 1},
			{name: "withArticle", repo: 1, section: "b", reason: spam, created: 3, closed: 1},
			{name: "theirs", repo: 4, reason: spam, created: 3, closed: 1}, // o's article
			{name: "closed", repo: 1, section: "c", reason: spam, created: 3, closed: 1},
			{name: "twin", repo: 1, section: "d", reason: spam, created: 3, closed: 1},
			{name: "twinOpen", repo: 1, section: "d", reason: spam, created: 4},
		})
		_, err := db.Exec(ctx, "UPDATE moderation_case SET merged_into_issue_id = ?, resolution = ? WHERE issue_id = ?", c["open"].ID, moderation_model.ResolutionMerged, c["merged"].ID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE moderation_case SET resolution = ? WHERE issue_id = ?", moderation_model.ResolutionArticleRemoved, c["withArticle"].ID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE moderation_case SET target_user_id = 5 WHERE issue_id = ?", c["theirs"].ID)
		require.NoError(t, err)

		for name, tc := range map[string]struct {
			name, reason string
			want         error
		}{
			"NotClosed":   {name: "open", reason: "Again.", want: ErrNotClosed},
			"Merged":      {name: "merged", reason: "Again.", want: ErrMerged},
			"WithArticle": {name: "withArticle", reason: "Again.", want: ErrMerged},
			"OpenCase":    {name: "twin", reason: "Again.", want: ErrOpenCaseExists},
			"CannotAct":   {name: "theirs", reason: "Again.", want: ErrCannotAct},
			"NoReason":    {name: "closed", reason: "  ", want: ErrBadReason},
			"LongReason":  {name: "closed", reason: strings.Repeat("é", moderation_model.MaxAuditSummaryLength+1), want: ErrBadReason},
			// the case's state comes before the reason
			"NotClosedFirst": {name: "open", reason: "", want: ErrNotClosed},
			"MergedFirst":    {name: "merged", reason: "", want: ErrMerged},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := ReopenCase(ctx, o, c[tc.name].ID, tc.reason)
				require.ErrorIs(t, err, tc.want)
				assert.Zero(t, getCase(t, c[tc.name].ID).ReopenedCount)
				assert.Empty(t, auditOf(t, c[tc.name].ID))
				assert.Equal(t, tc.name != "open", isClosed(t, c[tc.name].ID), "a later row still finds it as it was")
			})
		}

		view, err := BuildCaseView(ctx, o, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c["twin"].ID}), getCase(t, c["twin"].ID))
		require.NoError(t, err)
		assert.False(t, view.Decision.CanReopen, "a newer open case has its part and reason")

		_, err = ReopenCase(ctx, &user_model.User{ID: 2, IsActive: true}, c["closed"].ID, "Again.")
		require.ErrorIs(t, err, util.ErrPermissionDenied, "only moderators")
		_, err = ReopenCase(ctx, o, 99999, "Again.")
		require.ErrorIs(t, err, util.ErrNotExist, "not a case")
	})

	t.Run("Reopen", func(t *testing.T) {
		f.reset(t)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "r", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["r"]
		reasons := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8, 9}, false)
		_, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed."})
		require.NoError(t, err)
		backdateDecision(t, caseIssue.ID)

		// any moderator who can act on it, not only its holder
		issue, err := ReopenCase(ctx, o, caseIssue.ID, "  The fix was reverted.  ")
		require.NoError(t, err)
		assert.False(t, issue.IsClosed)
		assert.False(t, isClosed(t, caseIssue.ID))
		got := getCase(t, caseIssue.ID)
		assert.True(t, got.IsReexamining())
		assert.Equal(t, 1, got.ReopenedCount)
		assert.Empty(t, assigneeIDs(t, caseIssue.ID), "back to the Queue")
		assert.Zero(t, got.AssignedUnix)
		assert.Equal(t, moderation_model.DecisionResolved, got.Decision, "the earlier decision stays until a new one")
		for _, r := range reasons {
			assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, caseIssue.ID)[r.ID].Verdict)
			assert.True(t, isClosed(t, r.ID), "the reason issues stay closed")
		}
		audit := auditOf(t, caseIssue.ID)
		require.NotEmpty(t, audit)
		last := audit[len(audit)-1]
		assert.Equal(t, moderation_model.AuditReopened, last.Action)
		assert.Equal(t, "The fix was reverted.", last.Summary)
		assert.Equal(t, o.ID, last.ActorID)

		view, err := BuildCaseView(ctx, m, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}), got)
		require.NoError(t, err)
		assert.False(t, view.Decision.CanReopen, "open")
		assert.True(t, view.Banners.Reopened)
		assert.Equal(t, "The fix was reverted.", view.Banners.ReopenReason)

		_, err = ReopenCase(ctx, o, caseIssue.ID, "Again.")
		require.ErrorIs(t, err, ErrNotClosed)
	})

	t.Run("Reversal", func(t *testing.T) {
		// Remove the article with Warn, reopen, then No violation: the removal is reversed.
		f.reset(t)
		untombstone(t, 4)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "x", repo: 4, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["x"]
		_, err := db.Exec(ctx, "UPDATE moderation_case SET target_user_id = 5 WHERE issue_id = ?", caseIssue.ID) // repo4's owner
		require.NoError(t, err)
		reasons := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8, 9}, false)
		now := timeutil.TimeStampNow()
		violationsBefore, err := moderation_model.CountUpheldViolations(ctx, 5)
		require.NoError(t, err)
		warningsBefore, err := moderation_model.CountActiveWarnings(ctx, 5, now)
		require.NoError(t, err)

		_, err = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{
			Decision: moderation_model.DecisionRemoved, OwnerNote: "Removed.", RemoveScope: moderation_model.RemoveArticle, OwnerAction: OwnerActionWarn,
		})
		require.NoError(t, err)
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4}).IsModerationTombstone())
		removed, err := moderation_model.HasPriorRemoval(ctx, 4, 0)
		require.NoError(t, err)
		assert.True(t, removed)
		warned, err := moderation_model.CountActiveWarnings(ctx, 5, timeutil.TimeStampNow())
		require.NoError(t, err)
		assert.Equal(t, warningsBefore+1, warned, "the Remove warned")
		violated, err := moderation_model.CountUpheldViolations(ctx, 5)
		require.NoError(t, err)
		assert.Equal(t, violationsBefore+1, violated, "and counts on the record")
		view, err := BuildCaseView(ctx, admin, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}), getCase(t, caseIssue.ID))
		require.NoError(t, err)
		assert.True(t, view.Decision.CanReopen)
		backdateDecision(t, caseIssue.ID)

		_, err = ReopenCase(ctx, admin, caseIssue.ID, "The source was there.")
		require.NoError(t, err)
		_, err = AssignToMe(ctx, m, caseIssue.ID)
		require.NoError(t, err)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionDismissed, OwnerNote: "Sorry.", ReporterNote: "It was sourced."})
		require.NoError(t, err)

		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 2)
		assert.True(t, comments[0].CommentMetaData.ModerationDecision.Superseded, "the earlier decision")
		assert.False(t, comments[1].CommentMetaData.ModerationDecision.Superseded)
		for _, r := range reasons {
			assert.Equal(t, moderation_model.VerdictDismissed, reportsOf(t, caseIssue.ID)[r.ID].Verdict)
			assert.True(t, isClosed(t, r.ID))
			labels := labelNames(t, r.ID)
			assert.Contains(t, labels, moderation_model.LabelOutcomeDismissed)
			assert.NotContains(t, labels, moderation_model.LabelOutcomeUpheld)
		}
		got := getCase(t, caseIssue.ID)
		assert.Equal(t, moderation_model.DecisionDismissed, got.Decision)
		assert.Empty(t, got.RemoveScope)
		assert.False(t, got.IsReexamining())
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4}).IsTombstone(), "the tombstone is lifted")

		warnings, err := moderation_model.CountActiveWarnings(ctx, 5, timeutil.TimeStampNow())
		require.NoError(t, err)
		assert.Equal(t, warningsBefore, warnings, "the warning is overturned")
		violations, err := moderation_model.CountUpheldViolations(ctx, 5)
		require.NoError(t, err)
		assert.Equal(t, violationsBefore, violations)
		removed, err = moderation_model.HasPriorRemoval(ctx, 4, 0)
		require.NoError(t, err)
		assert.False(t, removed)

		var actions []moderation_model.AuditAction
		var overturned *moderation_model.Audit
		for _, a := range auditOf(t, caseIssue.ID) {
			actions = append(actions, a.Action)
			if a.Action == moderation_model.AuditOverturned {
				overturned = a
			}
		}
		require.NotNil(t, overturned, "%v", actions)
		assert.Equal(t, "to:"+moderation_model.DecisionDismissed, overturned.Summary)
	})

	t.Run("RemoveAgain", func(t *testing.T) {
		// Remove the article with Warn, reopen, then the same again: the warning and the
		// tombstone are kept, nothing is overturned, and no second warning is given.
		f.reset(t)
		untombstone(t, 4)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "x", repo: 4, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["x"]
		_, err := db.Exec(ctx, "UPDATE moderation_case SET target_user_id = 5 WHERE issue_id = ?", caseIssue.ID)
		require.NoError(t, err)
		addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)
		removeWarn := DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Removed.", RemoveScope: moderation_model.RemoveArticle, OwnerAction: OwnerActionWarn}
		_, err = ApplyDecision(ctx, m, caseIssue.ID, removeWarn)
		require.NoError(t, err)
		warned, err := moderation_model.CountActiveWarnings(ctx, 5, timeutil.TimeStampNow())
		require.NoError(t, err)
		backdateDecision(t, caseIssue.ID)
		_, err = ReopenCase(ctx, admin, caseIssue.ID, "Check again.")
		require.NoError(t, err)
		_, err = AssignToMe(ctx, m, caseIssue.ID)
		require.NoError(t, err)

		view, err := BuildCaseView(ctx, m, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID}), getCase(t, caseIssue.ID))
		require.NoError(t, err)
		assert.True(t, view.Decision.CanWarn, "the earlier decision's warning can be kept")
		_, err = ApplyDecision(ctx, m, caseIssue.ID, removeWarn)
		require.NoError(t, err)

		assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4}).IsModerationTombstone())
		after, err := moderation_model.CountActiveWarnings(ctx, 5, timeutil.TimeStampNow())
		require.NoError(t, err)
		assert.Equal(t, warned, after, "the warning is kept, not given again")
		for _, a := range auditOf(t, caseIssue.ID) {
			assert.NotEqual(t, moderation_model.AuditOverturned, a.Action)
		}
		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 2)
		assert.True(t, comments[0].CommentMetaData.ModerationDecision.Superseded)
	})

	t.Run("ArticleRemovedByAnother", func(t *testing.T) {
		// Another case removed the article after this one closed: this one can't reopen.
		f.reset(t)
		untombstone(t, 4)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "done", repo: 4, section: "a", reason: spam, created: 3, closed: 1},
			{name: "remover", repo: 4, reason: spam, created: 3, assignee: m.ID, assigned: 1},
		})
		_, err := ApplyDecision(ctx, m, c["remover"].ID, removeArticle("Removed."))
		require.NoError(t, err)
		canReopen := func(t *testing.T, name string) bool {
			t.Helper()
			view, err := BuildCaseView(ctx, admin, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c[name].ID}), getCase(t, c[name].ID))
			require.NoError(t, err)
			return view.Decision.CanReopen
		}
		assert.False(t, canReopen(t, "done"), "the page offers no reopen it would refuse")
		assert.True(t, canReopen(t, "remover"))
		_, err = ReopenCase(ctx, admin, c["done"].ID, "Look again.")
		require.ErrorIs(t, err, ErrArticleRemoved)
		assert.True(t, isClosed(t, c["done"].ID))
		backdateDecision(t, c["remover"].ID)
		_, err = ReopenCase(ctx, admin, c["remover"].ID, "Look again.")
		require.NoError(t, err, "the case that removed it can")
	})

	t.Run("ReopenedEscalatedThenDecided", func(t *testing.T) {
		// An escalation between the reopen and the new decision doesn't end the re-examination.
		f.reset(t)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "e", repo: 1, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["e"]
		reason := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)[0]
		_, err := ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionDismissed, OwnerNote: "Fine.", ReporterNote: "On topic."})
		require.NoError(t, err)
		backdateDecision(t, caseIssue.ID)
		// a resolution the new decision doesn't give is cleared
		_, err = db.Exec(ctx, "UPDATE moderation_case SET resolution = ? WHERE issue_id = ?", moderation_model.ResolutionSourcesAdded, caseIssue.ID)
		require.NoError(t, err)
		_, err = ReopenCase(ctx, o, caseIssue.ID, "It isn't.")
		require.NoError(t, err)
		_, err = AssignToMe(ctx, m, caseIssue.ID)
		require.NoError(t, err)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionEscalated})
		require.NoError(t, err)
		_, err = ApplyDecision(ctx, admin, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "Fixed now."})
		require.NoError(t, err)
		assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, caseIssue.ID)[reason.ID].Verdict)
		labels := labelNames(t, reason.ID)
		assert.Contains(t, labels, moderation_model.LabelOutcomeUpheld)
		assert.NotContains(t, labels, moderation_model.LabelOutcomeDismissed)
		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 3)
		assert.True(t, comments[0].CommentMetaData.ModerationDecision.Superseded)
		assert.False(t, comments[1].CommentMetaData.ModerationDecision.Superseded, "the escalation isn't what was superseded")
		assert.Empty(t, getCase(t, caseIssue.ID).Resolution)
	})
}
