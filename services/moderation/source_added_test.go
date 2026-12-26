// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/repository"
	"code.gitea.io/gitea/modules/setting"
	files_service "code.gitea.io/gitea/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sourcesArticle is repository 1 with commits of its own, for the requested sources' tests.
type sourcesArticle struct {
	repo    *repo_model.Repository
	gitRepo *git.Repository
}

func newSourcesArticle(t *testing.T) *sourcesArticle {
	t.Helper()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, repo.LoadOwner(t.Context()))
	// see TestRemoveSection
	require.NoError(t, os.RemoveAll(filepath.Join(repo.RepoPath(), "hooks")))
	gitRepo, err := gitrepo.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	t.Cleanup(func() { gitRepo.Close() })
	return &sourcesArticle{repo: repo, gitRepo: gitRepo}
}

// write commits the README and returns the push, as the notifier gets it.
func (a *sourcesArticle) write(t *testing.T, content string) *repository.PushUpdateOptions {
	t.Helper()
	before, err := a.gitRepo.GetBranchCommitID(a.repo.DefaultBranch)
	require.NoError(t, err)
	_, err = files_service.ChangeRepoFiles(t.Context(), a.repo, a.repo.Owner, &files_service.ChangeRepoFilesOptions{
		Files:        []*files_service.ChangeRepoFile{{Operation: "update", TreePath: "README.md", FromTreePath: "README.md", ContentReader: strings.NewReader(content)}},
		Message:      "edit",
		OldBranch:    a.repo.DefaultBranch,
		LastCommitID: before,
		InternalPush: true,
	})
	require.NoError(t, err)
	after, err := a.gitRepo.GetBranchCommitID(a.repo.DefaultBranch)
	require.NoError(t, err)
	return &repository.PushUpdateOptions{RefFullName: git.RefNameFromBranch(a.repo.DefaultBranch), OldCommitID: before, NewCommitID: after}
}

func TestArticlePushed(t *testing.T) {
	unittest.PrepareTestEnv(t) // the repositories too: this test commits
	t.Cleanup(func() { unittest.PrepareTestEnv(t) })
	f := setupAssignTest(t, "pushed-moderation", "pushed-cases")
	ctx := t.Context()
	article := newSourcesArticle(t)
	owner := article.repo.Owner
	org, err := user_model.GetUserByName(ctx, setting.Moderation.Org)
	require.NoError(t, err)

	const early, career = "user-content-early-life", "user-content-career"
	edit := func(old, now string) string {
		require.Contains(t, removeReadme, old)
		return strings.Replace(removeReadme, old, now, 1)
	}
	for name, tc := range map[string]struct {
		section   string
		content   string
		attention string
		spec      queueCase
		pusher    *user_model.User
		returned  bool
	}{
		"Section":        {section: early, content: edit("Born in 1900.", "Born in 1900.[^1]"), returned: true},
		"Subsection":     {section: early, content: edit("Two sisters.", "Three sisters."), returned: true},
		"AnotherSection": {section: early, content: edit("Worked at NASA.", "Worked at NASA for years.")},
		"HeadingRenamed": {section: career, content: edit("## Career", "## Work"), returned: true},
		"Introduction":   {section: moderation_model.SectionIntro, content: edit("Intro text.", "Better intro."), returned: true},
		"NotTheIntro":    {section: moderation_model.SectionIntro, content: edit("Two sisters.", "Three sisters.")},
		"WholeArticle":   {content: edit("Worked at NASA.", "Worked at ESA."), returned: true},
		"AfterAnAdmin":   {section: early, content: edit("1900", "1901"), attention: moderation_model.AttentionAdminDecided, returned: true},
		"AfterDeadline":  {section: early, content: edit("1900", "1901"), attention: moderation_model.AttentionDeadlinePassed, returned: true},
		"Replied":        {section: early, content: edit("1900", "1901"), attention: moderation_model.AttentionNeedsReply},
		"Undecided":      {section: early, content: edit("1900", "1901"), spec: queueCase{decision: "none"}},
		"Escalated":      {section: early, content: edit("1900", "1901"), spec: queueCase{decision: moderation_model.DecisionEscalated, needsAdmin: true}},
		"TheModerators":  {section: early, content: edit("1900", "1901"), pusher: org},
	} {
		t.Run(name, func(t *testing.T) {
			f.reset(t)
			article.write(t, removeReadme+"\n") // never the same content twice: an empty commit is refused
			article.write(t, removeReadme)
			spec := tc.spec
			spec.name, spec.repo, spec.section, spec.reason, spec.created, spec.assignee, spec.assigned = "c", 1, tc.section, moderation_model.ReasonNoSource, 60, f.m.ID, 50
			spec.attention = tc.attention
			switch spec.decision {
			case "":
				spec.decision = moderation_model.DecisionSourcesRequested
			case "none":
				spec.decision = ""
			}
			if tc.attention == "" && !spec.needsAdmin && tc.spec.decision == "" {
				spec.waitingOn = moderation_model.WaitingOnOwner
			}
			issue := createQueueCases(t, f.casesRepo, []queueCase{spec})["c"]
			before := getCase(t, issue.ID)
			pusher := tc.pusher
			if pusher == nil {
				pusher = owner
			}

			push := article.write(t, tc.content)
			require.NoError(t, articlePushed(ctx, pusher, article.repo, push))
			got := getCase(t, issue.ID)
			if !tc.returned {
				assert.Equal(t, before, got)
				assert.Empty(t, auditOf(t, issue.ID))
				return
			}
			assert.Equal(t, moderation_model.AttentionSourceAdded, got.Attention)
			assert.Empty(t, got.WaitingOn)
			assert.Greater(t, got.AssignedUnix, before.AssignedUnix, "its moderator's 48 hours start again")
			entries := auditOf(t, issue.ID)
			require.Len(t, entries, 1)
			assert.Equal(t, moderation_model.AuditReturnedToModerator, entries[0].Action)
			assert.Equal(t, moderation_model.AttentionSourceAdded, entries[0].Summary)
			assert.Equal(t, moderation_model.ActorUser, entries[0].ActorRole)
			assert.Equal(t, owner.ID, entries[0].ActorID)

			require.NoError(t, articlePushed(ctx, pusher, article.repo, push))
			assert.Len(t, auditOf(t, issue.ID), 1, "one return for several edits")
		})
	}

	t.Run("AFlaggedPassagesSection", func(t *testing.T) {
		// A case can flag passages of other sections, after Change part or a merge.
		f.reset(t)
		article.write(t, removeReadme+"\n")
		article.write(t, removeReadme)
		issue := createQueueCases(t, f.casesRepo, []queueCase{{name: "c", repo: 1, section: early, reason: moderation_model.ReasonNoSource, created: 3, decision: moderation_model.DecisionSourcesRequested}})["c"]
		encoded, err := moderation_model.MarshalFlaggedBlocks([]moderation_model.FlaggedBlock{{SubmissionID: 1, SectionAnchor: career}, {SubmissionID: 2}})
		require.NoError(t, err)
		require.NoError(t, moderation_model.SetFlaggedBlocks(ctx, issue.ID, encoded))
		require.NoError(t, articlePushed(ctx, owner, article.repo, article.write(t, edit("Intro text.", "Other intro."))))
		assert.Empty(t, getCase(t, issue.ID).Attention, "a block's empty section is not the whole article")
		require.NoError(t, articlePushed(ctx, owner, article.repo, article.write(t, edit("NASA", "ESA"))))
		assert.Equal(t, moderation_model.AttentionSourceAdded, getCase(t, issue.ID).Attention)
	})

	t.Run("AnIntroductionPassage", func(t *testing.T) {
		// Moved from the introduction to another part, with its passage.
		f.reset(t)
		article.write(t, removeReadme+"\n")
		article.write(t, removeReadme)
		issue := createQueueCases(t, f.casesRepo, []queueCase{{name: "c", repo: 1, section: career, reason: moderation_model.ReasonNoSource, created: 3, decision: moderation_model.DecisionSourcesRequested}})["c"]
		encoded, err := moderation_model.MarshalFlaggedBlocks([]moderation_model.FlaggedBlock{{SubmissionID: 1, SourceStart: 20, SourceEnd: 31, Quote: "Intro text."}})
		require.NoError(t, err)
		require.NoError(t, moderation_model.SetFlaggedBlocks(ctx, issue.ID, encoded))
		require.NoError(t, articlePushed(ctx, owner, article.repo, article.write(t, edit("Intro text.", "Intro text.[^1]"))))
		assert.Equal(t, moderation_model.AttentionSourceAdded, getCase(t, issue.ID).Attention)
	})

	t.Run("SeveralCases", func(t *testing.T) {
		f.reset(t)
		article.write(t, removeReadme+"\n")
		article.write(t, removeReadme)
		requested := queueCase{repo: 1, reason: moderation_model.ReasonNoSource, created: 3, decision: moderation_model.DecisionSourcesRequested}
		a, b := requested, requested
		a.name, a.section, b.name, b.section = "a", early, "b", career
		c := createQueueCases(t, f.casesRepo, []queueCase{a, b})
		require.NoError(t, articlePushed(ctx, owner, article.repo, article.write(t, edit("NASA", "ESA"))))
		assert.Empty(t, getCase(t, c["a"].ID).Attention)
		assert.Equal(t, moderation_model.AttentionSourceAdded, getCase(t, c["b"].ID).Attention)
	})

	t.Run("OldRevisionUnreadable", func(t *testing.T) {
		// Compared with the README the case was reported on.
		f.reset(t)
		article.write(t, removeReadme+"\n")
		reported := article.write(t, removeReadme).NewCommitID
		issue := createQueueCases(t, f.casesRepo, []queueCase{{name: "c", repo: 1, section: early, reason: moderation_model.ReasonNoSource, created: 3, decision: moderation_model.DecisionSourcesRequested}})["c"]
		addReport(t, f.casesRepo, issue, moderation_model.ReasonNoSource, 8, &moderation_model.Submission{AnchorStatus: moderation_model.AnchorSection, CommitSHA: reported, SectionAnchor: early}, false)
		push := article.write(t, edit("NASA", "ESA"))
		push.OldCommitID = git.Sha1ObjectFormat.EmptyObjectID().String()
		require.NoError(t, articlePushed(ctx, owner, article.repo, push))
		assert.Empty(t, getCase(t, issue.ID).Attention)
		push = article.write(t, edit("1900", "1901"))
		push.OldCommitID = git.Sha1ObjectFormat.EmptyObjectID().String()
		require.NoError(t, articlePushed(ctx, owner, article.repo, push))
		assert.Equal(t, moderation_model.AttentionSourceAdded, getCase(t, issue.ID).Attention)
	})

	t.Run("AnotherBranch", func(t *testing.T) {
		f.reset(t)
		issue := createQueueCases(t, f.casesRepo, []queueCase{{name: "c", repo: 1, reason: moderation_model.ReasonNoSource, created: 3, decision: moderation_model.DecisionSourcesRequested}})["c"]
		push := article.write(t, removeReadme+"\nMore.\n")
		push.RefFullName = git.RefNameFromBranch("draft")
		require.NoError(t, articlePushed(ctx, owner, article.repo, push))
		assert.Empty(t, getCase(t, issue.ID).Attention)
	})
}
