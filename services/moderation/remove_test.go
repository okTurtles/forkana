// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/db"
	git_model "code.gitea.io/gitea/models/git"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
	files_service "code.gitea.io/gitea/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// untombstone puts a repository back as the fixtures have it once the test is done.
func untombstone(t *testing.T, repoID int64) {
	t.Helper()
	t.Cleanup(func() {
		// t.Context() is canceled once the test is done
		_, err := db.Exec(context.Background(), "UPDATE repository SET is_tombstoned = ?, tombstoned_unix = 0, tombstone_reason = '' WHERE id = ?", false, repoID)
		require.NoError(t, err)
	})
}

func removeArticle(note string) DecisionInput {
	return DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: note, RemoveScope: moderation_model.RemoveArticle}
}

func TestRemoveArticle(t *testing.T) {
	f := setupAssignTest(t, "remove-moderation", "remove-cases")
	ctx := t.Context()
	m, o := f.m, f.o
	spam := moderation_model.ReasonOffTopicOrSpam

	t.Run("ClosesTheOtherCases", func(t *testing.T) {
		f.reset(t)
		untombstone(t, 1)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "rm", repo: 1, section: "career", reason: spam, created: 5, assignee: m.ID, assigned: 1},
			{name: "intro", repo: 1, section: moderation_model.SectionIntro, reason: spam, created: 4, assignee: o.ID, assigned: 1, waitingOn: moderation_model.WaitingOnOwner, decision: moderation_model.DecisionSourcesRequested},
			{name: "esc", repo: 1, reason: moderation_model.ReasonHateOrHarassment, created: 3, assignee: o.ID, assigned: 1, needsAdmin: true, waitingOn: moderation_model.WaitingOnAdmin, decision: moderation_model.DecisionEscalated},
			{name: "elsewhere", repo: 3, reason: spam, created: 3},
		})
		reason := addReasonIssues(t, f.casesRepo, c["rm"], spam, []int64{8}, false)[0]
		introReport := addReasonIssues(t, f.casesRepo, c["intro"], spam, []int64{9}, false)[0]
		introHeld := addReasonIssues(t, f.casesRepo, c["intro"], spam, []int64{10}, true)[0]
		escReport := addReasonIssues(t, f.casesRepo, c["esc"], moderation_model.ReasonHateOrHarassment, []int64{8}, false)[0]

		res, err := ApplyDecision(ctx, m, c["rm"].ID, removeArticle("The article breaks the rules."))
		require.NoError(t, err)
		assert.True(t, res.Closed)
		assert.Empty(t, res.CommitSHA)
		assert.Equal(t, []CaseRef{
			{Index: c["intro"].Index, Link: CaseLink(c["intro"].Index)},
			{Index: c["esc"].Index, Link: CaseLink(c["esc"].Index)},
		}, res.ClosedCases)

		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		assert.True(t, repo.IsModerationTombstone())

		got := getCase(t, c["rm"].ID)
		assert.Equal(t, moderation_model.DecisionRemoved, got.Decision)
		assert.Equal(t, moderation_model.RemoveArticle, got.RemoveScope)
		assert.Empty(t, got.Resolution)
		assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, c["rm"].ID)[reason.ID].Verdict)
		assert.Contains(t, labelNames(t, c["rm"].ID), moderation_model.LabelDecisionRemoved)
		meta := decisionComments(t, c["rm"].ID)[0].CommentMetaData.ModerationDecision
		assert.Equal(t, moderation_model.RemoveArticle, meta.Scope)
		assert.Equal(t, OwnerActionNone, meta.OwnerAction)

		for _, name := range []string{"intro", "esc"} {
			other := getCase(t, c[name].ID)
			assert.True(t, isClosed(t, c[name].ID), name)
			assert.Equal(t, moderation_model.ResolutionArticleRemoved, other.Resolution, name)
			assert.Empty(t, other.WaitingOn, name)
			assert.False(t, other.NeedsAdmin, name)
			labels := labelNames(t, c[name].ID)
			assert.Contains(t, labels, moderation_model.LabelResolutionArticleRemoved, name)
			assert.NotContains(t, labels, moderation_model.LabelStatusNeedsAdmin, name)
			assert.Empty(t, decisionComments(t, c[name].ID), "no decision of its own")
			audit := auditOf(t, c[name].ID)
			require.Len(t, audit, 1, name)
			assert.Equal(t, moderation_model.AuditClosedWithArticle, audit[0].Action)
			assert.Equal(t, "by:"+strconv.FormatInt(c["rm"].ID, 10), audit[0].Summary)
		}
		for _, r := range []*issues_model.Issue{introReport, escReport} {
			assert.True(t, isClosed(t, r.ID))
			assert.NotContains(t, labelNames(t, r.ID), moderation_model.LabelOutcomeUpheld)
			assert.NotContains(t, labelNames(t, r.ID), moderation_model.LabelOutcomeDismissed)
		}
		assert.Equal(t, moderation_model.VerdictClosed, reportsOf(t, c["intro"].ID)[introReport.ID].Verdict)
		assert.Equal(t, moderation_model.VerdictPending, reportsOf(t, c["intro"].ID)[introHeld.ID].Verdict, "a held report waits")
		assert.False(t, isClosed(t, introHeld.ID))
		assert.False(t, isClosed(t, c["elsewhere"].ID), "another article's case")
	})

	t.Run("AuthorTombstone", func(t *testing.T) {
		f.reset(t)
		untombstone(t, 3)
		_, err := db.Exec(ctx, "UPDATE repository SET is_tombstoned = ?, tombstone_reason = ? WHERE id = 3", true, repo_model.TombstoneByAuthor)
		require.NoError(t, err)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", repo: 3, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["a"]
		res, err := ApplyDecision(ctx, m, caseIssue.ID, removeArticle("Removed."))
		require.NoError(t, err)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
		assert.True(t, repo.IsTombstone())
		assert.Equal(t, repo_model.TombstoneByAuthor, repo.TombstoneReason, "only recorded")
		assert.Empty(t, res.ClosedCases)
		assert.True(t, isClosed(t, caseIssue.ID))
		got := getCase(t, caseIssue.ID)
		assert.Equal(t, moderation_model.DecisionRemoved, got.Decision)
		assert.Equal(t, moderation_model.RemoveArticle, got.RemoveScope)
	})

	t.Run("AfterTheDeadline", func(t *testing.T) {
		for name, tc := range map[string]struct {
			deadline int64
			want     string
		}{
			"Passed":  {deadline: -2, want: moderation_model.ResolutionRemovedAfterDeadline},
			"NotYet":  {deadline: 48, want: ""},
			"NoneSet": {deadline: 0, want: ""},
		} {
			t.Run(name, func(t *testing.T) {
				f.reset(t)
				untombstone(t, 1)
				caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{
					name: "d", repo: 1, reason: spam, created: 300, assignee: m.ID, assigned: 1,
					waitingOn: moderation_model.WaitingOnOwner, decision: moderation_model.DecisionSourcesRequested, deadline: tc.deadline,
				}})["d"]
				_, err := ApplyDecision(ctx, m, caseIssue.ID, removeArticle("Removed."))
				require.NoError(t, err)
				assert.Equal(t, tc.want, getCase(t, caseIssue.ID).Resolution)
			})
		}
	})

	t.Run("Fields", func(t *testing.T) {
		for name, tc := range map[string]struct {
			spec queueCase
			in   DecisionInput
			want error
		}{
			"NoScope":           {in: DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "x"}, want: ErrBadScope},
			"UnknownScope":      {in: DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "x", RemoveScope: "page"}, want: ErrBadScope},
			"SectionOfWhole":    {spec: queueCase{section: moderation_model.SectionWholeArticle}, in: DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "x", RemoveScope: moderation_model.RemoveSection}, want: ErrBadScope},
			"Suspend":           {in: DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "x", RemoveScope: moderation_model.RemoveArticle, OwnerAction: "suspend"}, want: ErrBadOwnerAction},
			"OutsideRemove":     {in: DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "x", OwnerAction: OwnerActionNone}, want: ErrBadOwnerAction},
			"UnderEscalate":     {in: DecisionInput{Decision: moderation_model.DecisionEscalated, AdminNote: "x", OwnerAction: OwnerActionWarn}, want: ErrBadOwnerAction},
			"NoOwnerNote":       {in: DecisionInput{Decision: moderation_model.DecisionRemoved, RemoveScope: moderation_model.RemoveArticle}, want: ErrOwnerNoteRequired},
			"NotAboutArticles":  {spec: queueCase{kind: moderation_model.CaseKindUser, repo: -1}, in: removeArticle("x"), want: ErrBadDecision},
			"NoArticleToSource": {spec: queueCase{kind: moderation_model.CaseKindUser, repo: -1}, in: DecisionInput{Decision: moderation_model.DecisionSourcesRequested, OwnerNote: "x"}, want: ErrBadDecision},
		} {
			t.Run(name, func(t *testing.T) {
				f.reset(t)
				untombstone(t, 1) // a wrong success fails here, not in a later subtest
				spec := tc.spec
				spec.name, spec.reason, spec.created, spec.assignee, spec.assigned = "x", spam, 3, m.ID, 1
				switch spec.repo {
				case 0:
					spec.repo = 1
				case -1:
					spec.repo = 0
				}
				// SectionWholeArticle is "": that row keeps it
				if spec.section == "" && spec.repo != 0 && name != "SectionOfWhole" {
					spec.section = "career"
				}
				caseIssue := createQueueCases(t, f.casesRepo, []queueCase{spec})["x"]
				_, err := ApplyDecision(ctx, m, caseIssue.ID, tc.in)
				require.ErrorIs(t, err, tc.want)
				assert.Empty(t, decisionComments(t, caseIssue.ID))
				assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).IsTombstone())
			})
		}
	})

	t.Run("Warn", func(t *testing.T) {
		f.reset(t)
		untombstone(t, 1)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "warn", repo: 1, section: "career", reason: spam, created: 3, assignee: m.ID, assigned: 1},
			{name: "again", repo: 1, section: "early-life", reason: spam, created: 3, assignee: m.ID, assigned: 1},
			{name: "org", repo: 3, reason: spam, created: 3, assignee: m.ID, assigned: 1},
		})
		// the cases' owners: the articles' owners, a person (user2) and an organization (org3)
		for name, owner := range map[string]int64{"warn": 2, "again": 2, "org": 3} {
			_, err := db.Exec(ctx, "UPDATE moderation_case SET target_user_id = ? WHERE issue_id = ?", owner, c[name].ID)
			require.NoError(t, err)
		}
		warn := func(scope string) DecisionInput {
			return DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Removed.", RemoveScope: scope, OwnerAction: OwnerActionWarn}
		}
		view := func(t *testing.T, name string) CaseDecision {
			t.Helper()
			issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c[name].ID})
			v, err := BuildCaseView(ctx, m, issue, getCase(t, c[name].ID))
			require.NoError(t, err)
			return v.Decision
		}
		assert.True(t, view(t, "warn").CanWarn)
		assert.False(t, view(t, "org").CanWarn, "an organization's article")

		_, err := ApplyDecision(ctx, m, c["org"].ID, warn(moderation_model.RemoveArticle))
		require.ErrorIs(t, err, ErrBadOwnerAction)
		_, err = ApplyDecision(ctx, m, c["warn"].ID, DecisionInput{Decision: moderation_model.DecisionResolved, OwnerNote: "x", OwnerAction: OwnerActionWarn})
		require.ErrorIs(t, err, ErrBadOwnerAction, "only under Remove")

		// a warning already in force from the case: refused, and nothing is written
		_, err = IssueWarning(ctx, WarningOptions{Doer: m, CaseIssueID: c["again"].ID})
		require.NoError(t, err)
		assert.False(t, view(t, "again").CanWarn)
		_, err = ApplyDecision(ctx, m, c["again"].ID, warn(moderation_model.RemoveArticle))
		require.ErrorIs(t, err, ErrAlreadyWarned)
		assert.Empty(t, decisionComments(t, c["again"].ID))
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).IsTombstone())

		before, err := moderation_model.CountActiveWarnings(ctx, 2, timeutil.TimeStampNow())
		require.NoError(t, err)
		_, err = ApplyDecision(ctx, m, c["warn"].ID, warn(moderation_model.RemoveArticle))
		require.NoError(t, err)
		after, err := moderation_model.CountActiveWarnings(ctx, 2, timeutil.TimeStampNow())
		require.NoError(t, err)
		assert.Equal(t, before+1, after, "one warning")
		var actions []moderation_model.AuditAction
		for _, a := range auditOf(t, c["warn"].ID) {
			actions = append(actions, a.Action)
		}
		assert.Equal(t, []moderation_model.AuditAction{moderation_model.AuditWarned, moderation_model.AuditDecided}, actions)
		assert.Equal(t, OwnerActionWarn, decisionComments(t, c["warn"].ID)[0].CommentMetaData.ModerationDecision.OwnerAction)
	})

	t.Run("Race", func(t *testing.T) {
		// Two Remove decisions on two cases of one article: the article's lock serializes them,
		// and the second finds its case closed with the article.
		f.reset(t)
		untombstone(t, 1)
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "a", repo: 1, section: "career", reason: spam, created: 3, assignee: m.ID, assigned: 1},
			{name: "b", repo: 1, section: "early-life", reason: spam, created: 3, assignee: o.ID, assigned: 1},
		})
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, pair := range []struct {
			doer *user_model.User
			name string
		}{{m, "a"}, {o, "b"}} {
			wg.Go(func() {
				_, errs[i] = ApplyDecision(ctx, pair.doer, c[pair.name].ID, removeArticle("Removed."))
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
		decided := len(decisionComments(t, c["a"].ID)) + len(decisionComments(t, c["b"].ID))
		assert.Equal(t, 1, decided)
	})
}

const removeReadme = "---\ntitle: Ada\n---\n\nIntro text.\n\n## Early life\n\nBorn in 1900.\n\n### Family\n\nTwo sisters.\n\n## Career\n\nWorked at NASA.\n"

func TestRemoveSection(t *testing.T) {
	unittest.PrepareTestEnv(t) // the repositories too: this test commits
	t.Cleanup(func() { unittest.PrepareTestEnv(t) })
	f := setupAssignTest(t, "section-moderation", "section-cases")
	ctx := t.Context()
	m, o := f.m, f.o
	spam := moderation_model.ReasonOffTopicOrSpam
	article := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, article.LoadOwner(ctx))
	// The fixture's hooks run $GITEA_ROOT/gitea, which unit tests don't build: without them, a
	// push works whether or not a binary was left there. The cleanup copies the repositories back.
	require.NoError(t, os.RemoveAll(filepath.Join(article.RepoPath(), "hooks")))
	org, err := user_model.GetUserByName(ctx, setting.Moderation.Org)
	require.NoError(t, err)

	head := func(t *testing.T) string {
		t.Helper()
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		id, err := gitRepo.GetBranchCommitID(article.DefaultBranch)
		require.NoError(t, err)
		return id
	}
	readme := func(t *testing.T) string {
		t.Helper()
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		commit, err := gitRepo.GetBranchCommit(article.DefaultBranch)
		require.NoError(t, err)
		raw, _, err := readArticleOf(commit)
		require.NoError(t, err)
		return string(raw)
	}
	write := func(t *testing.T, doer *user_model.User, content string) error {
		t.Helper()
		_, err := files_service.ChangeRepoFiles(ctx, article, doer, &files_service.ChangeRepoFilesOptions{
			Files:        []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", FromTreePath: "README.md", ContentReader: strings.NewReader(content)}},
			Message:      "edit",
			OldBranch:    article.DefaultBranch,
			LastCommitID: head(t),
			InternalPush: true, // no server runs the hooks in this test
		})
		return err
	}
	removeSectionOf := func(t *testing.T, doer *user_model.User, caseIssue *issues_model.Issue) (*DecisionResult, error) {
		t.Helper()
		return ApplyDecision(ctx, doer, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Unsourced.", RemoveScope: moderation_model.RemoveSection})
	}

	t.Run("Section", func(t *testing.T) {
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "s", repo: 1, section: "user-content-early-life", reason: spam, created: 3, assignee: m.ID, assigned: 1}})["s"]
		reason := addReasonIssues(t, f.casesRepo, caseIssue, spam, []int64{8}, false)[0]

		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: caseIssue.ID})
		view, err := BuildCaseView(ctx, m, issue, getCase(t, caseIssue.ID))
		require.NoError(t, err)
		assert.True(t, view.Decision.CanRemoveSection)

		res, err := removeSectionOf(t, m, caseIssue)
		require.NoError(t, err)
		assert.True(t, res.Closed)
		assert.Equal(t, head(t), res.CommitSHA)
		branch, err := git_model.GetBranch(ctx, article.ID, article.DefaultBranch)
		require.NoError(t, err)
		assert.Equal(t, res.CommitSHA, branch.CommitID, "the branch's row follows the commit")
		assert.Equal(t, "---\ntitle: Ada\n---\n\nIntro text.\n\n## Career\n\nWorked at NASA.\n", readme(t), "the section and its subsection")

		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		commit, err := gitRepo.GetCommit(res.CommitSHA)
		require.NoError(t, err)
		assert.Equal(t, RemoveSectionMessage, strings.TrimSpace(commit.CommitMessage))
		assert.Equal(t, org.GetPlaceholderEmail(), commit.Author.Email)
		assert.Equal(t, org.GetPlaceholderEmail(), commit.Committer.Email)
		assert.Equal(t, org.GitName(), commit.Author.Name)

		got := getCase(t, caseIssue.ID)
		assert.Equal(t, moderation_model.RemoveSection, got.RemoveScope)
		assert.Equal(t, moderation_model.VerdictUpheld, reportsOf(t, caseIssue.ID)[reason.ID].Verdict)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).IsTombstone())
	})

	t.Run("Introduction", func(t *testing.T) {
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "i", repo: 1, section: moderation_model.SectionIntro, reason: spam, created: 3, assignee: m.ID, assigned: 1}})["i"]
		_, err := removeSectionOf(t, m, caseIssue)
		require.NoError(t, err)
		assert.Equal(t, "---\ntitle: Ada\n---\n\n## Early life\n\nBorn in 1900.\n\n### Family\n\nTwo sisters.\n\n## Career\n\nWorked at NASA.\n", readme(t), "the front matter stays")
	})

	t.Run("RefusalsLeaveNoCommit", func(t *testing.T) {
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		c := createQueueCases(t, f.casesRepo, []queueCase{
			{name: "gone", repo: 1, section: "user-content-awards", reason: spam, created: 3, assignee: m.ID, assigned: 1},
			{name: "theirs", repo: 1, section: "user-content-career", reason: spam, created: 3, assignee: o.ID, assigned: 1},
		})
		before := head(t)
		issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: c["gone"].ID})
		view, err := BuildCaseView(ctx, m, issue, getCase(t, c["gone"].ID))
		require.NoError(t, err)
		assert.False(t, view.Decision.CanRemoveSection)

		_, err = removeSectionOf(t, m, c["gone"])
		require.ErrorIs(t, err, ErrSectionGone)
		_, err = removeSectionOf(t, m, c["theirs"])
		require.ErrorIs(t, err, ErrNotYours)
		assert.Equal(t, before, head(t))
		assert.Empty(t, decisionComments(t, c["gone"].ID))
		assert.Empty(t, decisionComments(t, c["theirs"].ID))
	})

	t.Run("Stale", func(t *testing.T) {
		// The README moved after it was read: ChangeRepoFiles refuses the old blob, which
		// removeSection answers as ErrStale.
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		gitRepo, err := gitrepo.OpenRepository(ctx, article)
		require.NoError(t, err)
		defer gitRepo.Close()
		old, err := gitRepo.GetBranchCommit(article.DefaultBranch)
		require.NoError(t, err)
		entry, err := old.GetTreeEntryByPath("README.md")
		require.NoError(t, err)
		require.NoError(t, write(t, article.Owner, removeReadme+"\nMore.\n"))
		_, err = files_service.ChangeRepoFiles(ctx, article, org, &files_service.ChangeRepoFilesOptions{
			Files:        []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", ContentReader: strings.NewReader("x\n"), SHA: entry.ID.String()}},
			Message:      RemoveSectionMessage,
			OldBranch:    article.DefaultBranch,
			LastCommitID: old.ID.String(),
			InternalPush: true, SkipBranchProtection: true,
		})
		require.Error(t, err)
		assert.True(t, isStaleCommit(err), "%v", err)
	})

	t.Run("ProtectedBranch", func(t *testing.T) {
		// A protected default branch that requires signed commits and lets nobody push: the
		// moderation commit still goes through, and an ordinary edit is still refused.
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		t.Cleanup(func() {
			_, err := db.Exec(context.Background(), "DELETE FROM protected_branch WHERE repo_id = ?", article.ID)
			require.NoError(t, err)
		})
		require.NoError(t, git_model.UpdateProtectBranch(ctx, article, &git_model.ProtectedBranch{
			RepoID: article.ID, RuleName: article.DefaultBranch, RequireSignedCommits: true,
		}, git_model.WhitelistOptions{}))
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "p", repo: 1, section: "user-content-career", reason: spam, created: 3, assignee: m.ID, assigned: 1}})["p"]
		_, err := removeSectionOf(t, m, caseIssue)
		require.NoError(t, err)
		assert.NotContains(t, readme(t), "## Career")
		err = write(t, article.Owner, "Edited.\n")
		assert.True(t, files_service.IsErrUserCannotCommit(err), "the owner's edit is still checked: %v", err)
	})

	t.Run("AnotherSectionAfterReopen", func(t *testing.T) {
		// Each removal deletes text, so the owner is told of each, with its own part.
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		_, err := db.Exec(ctx, "DELETE FROM notification")
		require.NoError(t, err)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "s", repo: 1, section: "user-content-family", title: "Family", reason: spam, created: 3, assignee: m.ID, assigned: 1}})["s"]
		_, err = db.Exec(ctx, "UPDATE moderation_case SET target_user_id = 2 WHERE issue_id = ?", caseIssue.ID)
		require.NoError(t, err)
		in := DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Unsourced.", RemoveScope: moderation_model.RemoveSection, OwnerAction: OwnerActionWarn}
		_, err = ApplyDecision(ctx, m, caseIssue.ID, in)
		require.NoError(t, err)
		_, err = ReopenCase(ctx, o, caseIssue.ID, "Another section.")
		require.NoError(t, err)
		_, err = AssignToMe(ctx, m, caseIssue.ID)
		require.NoError(t, err)
		_, err = ChangeCasePart(ctx, m, caseIssue.ID, "user-content-career")
		require.NoError(t, err)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, in)
		require.NoError(t, err)

		nl := activities_model.NotificationList{}
		require.NoError(t, db.GetEngine(ctx).Where("source = ? AND user_id = 2", activities_model.NotificationSourceModeration).Asc("id").Find(&nl))
		require.Len(t, nl, 2)
		notices, err := LoadNotices(ctx, nl)
		require.NoError(t, err)
		first, second := notices[nl[0].ID], notices[nl[1].ID]
		assert.Equal(t, NoticeWarning, first.Kind)
		assert.Equal(t, "Family", first.Part.Title, "not where the case is now")
		assert.Equal(t, NoticeRemoved, second.Kind, "the warning is kept, not given again")
		assert.Equal(t, "Career", second.Part.Title)
	})

	t.Run("AuthorTombstone", func(t *testing.T) {
		// The author deleted the article (forks keep it a tombstone): nothing to cut.
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		untombstone(t, 1)
		_, err := db.Exec(ctx, "UPDATE repository SET is_tombstoned = ?, tombstone_reason = ? WHERE id = 1", true, repo_model.TombstoneByAuthor)
		require.NoError(t, err)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "a", repo: 1, section: "user-content-career", reason: spam, created: 3, assignee: m.ID, assigned: 1}})["a"]
		before := head(t)
		_, err = removeSectionOf(t, m, caseIssue)
		require.ErrorIs(t, err, ErrSectionGone)
		assert.Equal(t, before, head(t))
		assert.Empty(t, decisionComments(t, caseIssue.ID))
	})

	t.Run("SupersedesArticleRemoval", func(t *testing.T) {
		// Remove the article with Warn, reopen, then Remove this section with no action: the
		// section goes, the article is back and the warning is overturned.
		f.reset(t)
		require.NoError(t, write(t, article.Owner, removeReadme))
		untombstone(t, 1)
		caseIssue := createQueueCases(t, f.casesRepo, []queueCase{{name: "s", repo: 1, section: "user-content-career", reason: spam, created: 3, assignee: m.ID, assigned: 1}})["s"]
		_, err := db.Exec(ctx, "UPDATE moderation_case SET target_user_id = 2 WHERE issue_id = ?", caseIssue.ID)
		require.NoError(t, err)
		warnings := func(t *testing.T) int64 {
			t.Helper()
			n, err := moderation_model.CountActiveWarnings(ctx, 2, timeutil.TimeStampNow())
			require.NoError(t, err)
			return n
		}
		before := warnings(t)
		_, err = ApplyDecision(ctx, m, caseIssue.ID, DecisionInput{Decision: moderation_model.DecisionRemoved, OwnerNote: "Removed.", RemoveScope: moderation_model.RemoveArticle, OwnerAction: OwnerActionWarn})
		require.NoError(t, err)
		require.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).IsModerationTombstone())
		require.Equal(t, before+1, warnings(t))
		_, err = ReopenCase(ctx, o, caseIssue.ID, "Only the section.")
		require.NoError(t, err)
		_, err = AssignToMe(ctx, m, caseIssue.ID)
		require.NoError(t, err)

		res, err := removeSectionOf(t, m, caseIssue)
		require.NoError(t, err)
		assert.NotEmpty(t, res.CommitSHA)
		assert.NotContains(t, readme(t), "## Career")
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}).IsTombstone(), "the tombstone is lifted")
		assert.Equal(t, before, warnings(t), "the warning is overturned")
		comments := decisionComments(t, caseIssue.ID)
		require.Len(t, comments, 2)
		assert.True(t, comments[0].CommentMetaData.ModerationDecision.Superseded)
	})
}
