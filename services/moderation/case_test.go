// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/cache"
	"code.gitea.io/gitea/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildCaseView(t *testing.T) {
	f := setupAssignTest(t, "case-moderation", "case-cases")
	ctx := t.Context()
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}) // owns repository 1

	ten := []int64{4, 5, 8, 9, 10, 11, 12, 13, 14, 15}
	cases := createQueueCases(t, f.casesRepo, []queueCase{
		{name: "busy", repo: 1, reason: moderation_model.ReasonNoSource, created: 30, reporters: ten},
		{name: "other", repo: 1, section: moderation_model.SectionIntro, reason: moderation_model.ReasonDoxxing, created: 2, reporters: []int64{8}},
		{name: "small", repo: 1, section: "user-content-x", reason: moderation_model.ReasonOffTopicOrSpam, created: 1, reporters: []int64{8}},
		{name: "back", repo: 3, reason: moderation_model.ReasonDoxxing, created: 5, assignee: f.m.ID, assigned: 1, attention: moderation_model.AttentionNeedsReply},
		{name: "reop", repo: 3, reason: moderation_model.ReasonNoSource, created: 5, reopenedMinutes: 10},
		{name: "timedout", repo: 3, reason: moderation_model.ReasonOffTopicOrSpam, created: 5},
		{name: "user", kind: moderation_model.CaseKindUser, reason: moderation_model.ReasonHateOrHarassment, created: 5},
	})
	build := func(t *testing.T, doer *user_model.User, name string) *CaseView {
		t.Helper()
		issue := cases[name]
		view, err := BuildCaseView(ctx, doer, issue, getCase(t, issue.ID))
		require.NoError(t, err)
		return view
	}

	t.Run("BusyCase", func(t *testing.T) {
		view := build(t, f.admin, "busy")
		assert.Equal(t, cases["busy"].Index, view.Row.Index)
		assert.EqualValues(t, 10, view.Reports.Reporters, "the held report isn't counted")
		assert.False(t, view.Reports.Withheld)
		require.Len(t, view.Reports.Items, 11, "the held report is listed")
		// The fixture's held report is the only one with a reason issue, so it has the
		// smallest id and comes first; the others follow in the order they were filed.
		held := view.Reports.Items[0]
		assert.True(t, held.OnHold)
		assert.Equal(t, "It says "+queueSearchWord+".", held.Explanation, "the reason issue's content")
		for i, id := range ten {
			assert.Equal(t, id, view.Reports.Items[i+1].Reporter.ID, "oldest first")
		}

		require.Len(t, view.Switcher.Cases, 3, "the article's open cases")
		assert.Equal(t, 1, view.Switcher.Position, "oldest first")
		assert.Equal(t, cases["other"].Index, view.Switcher.Cases[1].Index)

		require.NotNil(t, view.Owner)
		assert.Equal(t, owner.ID, view.Owner.User.ID)
		assert.Zero(t, view.Owner.ActiveWarnings)
		assert.Empty(t, view.Owner.Status)

		// the fixture's reports carry no commit: the revision is the article's at the first report
		require.NotNil(t, view.Section)
		assert.NotEmpty(t, view.Section.CommitSHA)
		assert.Equal(t, view.Section.HeadSHA, view.Section.CommitSHA)
		assert.NotEmpty(t, view.Section.Lines, "the whole article")
		assert.True(t, view.Section.Unchanged)
		assert.NotEmpty(t, view.Parts)
		assert.True(t, view.CanChangePart)
		assert.False(t, build(t, f.m, "busy").CanChangePart, "a moderator who reported the case can't act on it")
	})

	t.Run("SectionGone", func(t *testing.T) {
		view := build(t, f.m, "small")
		require.NotNil(t, view.Section)
		assert.True(t, view.Section.NotInReported, "no such heading in the article")
		assert.True(t, view.Section.SectionGone)
		assert.Empty(t, view.Section.Changes)
	})

	t.Run("OwnCaseWithheld", func(t *testing.T) {
		view := build(t, owner, "busy")
		assert.True(t, view.Reports.Withheld, "reporters stay anonymous to the author")
		assert.Empty(t, view.Reports.Items)
		assert.EqualValues(t, 10, view.Reports.Reporters, "the count is still given")
		assert.False(t, view.CanChangePart)

		// a moderator who only reported the case sees everyone
		assert.False(t, build(t, f.o, "busy").Reports.Withheld)
	})

	t.Run("Banners", func(t *testing.T) {
		back := build(t, f.m, "back")
		assert.Equal(t, moderation_model.AttentionNeedsReply, back.Banners.Attention)
		assert.False(t, back.Banners.ReturnedAfterTimeout, "someone holds it")

		require.NoError(t, moderation_model.InsertAudit(ctx, &moderation_model.Audit{
			ActorRole: moderation_model.ActorModerator, Action: moderation_model.AuditReopened,
			CaseIssueID: cases["reop"].ID, Summary: "The sources were fake.",
		}))
		reop := build(t, f.m, "reop")
		assert.True(t, reop.Banners.Reopened)
		assert.Equal(t, "The sources were fake.", reop.Banners.ReopenReason)

		for _, a := range []moderation_model.AuditAction{moderation_model.AuditTaken, moderation_model.AuditReturnedToQueue} {
			summary := ""
			if a == moderation_model.AuditReturnedToQueue {
				summary = "timeout"
			}
			require.NoError(t, moderation_model.InsertAudit(ctx, &moderation_model.Audit{
				ActorRole: moderation_model.ActorAutomatic, Action: a, CaseIssueID: cases["timedout"].ID, Summary: summary,
			}))
		}
		assert.True(t, build(t, f.m, "timedout").Banners.ReturnedAfterTimeout)

		// The deadline shows only while sources are requested: a reopened case keeps the
		// issue's old one.
		_, err := db.Exec(ctx, "UPDATE issue SET deadline_unix = ? WHERE id IN (?, ?)", 4102444800, cases["back"].ID, cases["reop"].ID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE moderation_case SET decision = ? WHERE issue_id = ?", moderation_model.DecisionSourcesRequested, cases["back"].ID)
		require.NoError(t, err)
		cases["back"].DeadlineUnix, cases["reop"].DeadlineUnix = 4102444800, 4102444800
		assert.EqualValues(t, 4102444800, build(t, f.m, "back").Banners.DeadlineUnix)
		assert.Zero(t, build(t, f.m, "reop").Banners.DeadlineUnix)
	})

	t.Run("UserCase", func(t *testing.T) {
		view := build(t, f.m, "user")
		require.NotNil(t, view.Owner)
		assert.EqualValues(t, 5, view.Owner.User.ID, "the user the case is about")
		assert.False(t, view.Owner.RemovedBefore)
		assert.Nil(t, view.Section)
		assert.False(t, view.CanChangePart)
	})

	t.Run("MergedInto", func(t *testing.T) {
		_, err := db.Exec(ctx, "UPDATE moderation_case SET resolution = ?, merged_into_issue_id = ? WHERE issue_id = ?",
			moderation_model.ResolutionMerged, cases["other"].ID, cases["timedout"].ID)
		require.NoError(t, err)
		_, err = db.Exec(ctx, "UPDATE issue SET is_closed = ? WHERE id = ?", true, cases["timedout"].ID)
		require.NoError(t, err)
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: cases["timedout"].ID})
		view, err := BuildCaseView(ctx, f.m, issue, getCase(t, issue.ID))
		require.NoError(t, err)
		require.NotNil(t, view.MergedInto)
		assert.Equal(t, cases["other"].Index, view.MergedInto.Index)
		assert.Zero(t, view.Switcher.Position, "a closed case isn't in the switcher")
		assert.False(t, view.Banners.ReturnedAfterTimeout)
	})

	t.Run("ViewingChangesNothing", func(t *testing.T) {
		before := getCase(t, cases["back"].ID)
		audit := len(auditOf(t, cases["back"].ID))
		build(t, f.m, "back")
		assert.Equal(t, before, getCase(t, cases["back"].ID), "attention and the timer stay")
		assert.Len(t, auditOf(t, cases["back"].ID), audit)
	})

	t.Run("QueryCount", func(t *testing.T) {
		counter := &queryCounter{}
		db.GetXORMEngineForTesting().AddHook(counter)
		t.Cleanup(func() { counter.active.Store(false) })
		count := func(name string) int64 {
			reqCtx := cache.WithCacheContext(ctx)
			issue := cases[name]
			c := getCase(t, issue.ID)
			counter.n.Store(0)
			counter.active.Store(true)
			_, err := BuildCaseView(reqCtx, f.m, issue, c)
			counter.active.Store(false)
			require.NoError(t, err)
			return counter.n.Load()
		}
		// both on the same article, so they share its switcher; one has 10 reporters, one 1
		assert.Equal(t, count("small"), count("busy"), "the same queries for 1 reporter and for 10")
	})
}

func TestChangeCasePartChecksTheArticle(t *testing.T) {
	f := setupAssignTest(t, "part-moderation", "part-cases")
	ctx := t.Context()
	// repository 1's README starts with its heading: it has no introduction
	c := createQueueCases(t, f.casesRepo, []queueCase{
		{name: "x", repo: 1, section: moderation_model.SectionWholeArticle, reason: moderation_model.ReasonOffTopicOrSpam, created: 1},
	})
	_, err := ChangeCasePart(ctx, f.admin, c["x"].ID, moderation_model.SectionIntro)
	require.ErrorIs(t, err, util.ErrInvalidArgument, "only a part the page offers")
	_, err = ChangeCasePart(ctx, f.admin, c["x"].ID, "user-content-no-such-heading")
	require.ErrorIs(t, err, util.ErrInvalidArgument)

	res, err := ChangeCasePart(ctx, f.admin, c["x"].ID, "user-content-repo1")
	require.NoError(t, err)
	assert.Equal(t, "repo1", res.Case.SectionTitle)
}
