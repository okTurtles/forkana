// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/repository"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
)

// awaitsSource reports whether a change to the case's flagged sections brings it back as Source
// added. It goes by the decision, not by WaitingOn: a site admin's Request sources gives the
// case back to its moderator (admin_decided), so it never waits for the owner. A case already
// back as Source added, or because the owner replied, keeps that status.
func awaitsSource(c *moderation_model.Case) bool {
	return c.Decision == moderation_model.DecisionSourcesRequested && !c.NeedsAdmin && !c.KeepsAttentionAtDeadline()
}

// articlePushed gives the article's Request sources cases back to their moderator as Source
// added when a push to its default branch changed a flagged section. Whoever pushed counts: a
// maintainer, or the owner merging a change request. Whether it is enough is the moderator's
// call.
func articlePushed(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions) error {
	if !setting.Moderation.Enabled || opts.IsDelRef() || opts.RefFullName != git.RefNameFromBranch(repo.DefaultBranch) {
		return nil
	}
	// The moderation organization's own commit (Remove this section) isn't a source. It is also
	// pushed while ApplyDecision holds the article's lock, which returnAsSourceAdded takes: with
	// an immediate push queue, going on would wait for itself.
	if strings.EqualFold(pusher.Name, setting.Moderation.Org) {
		return nil
	}
	cases, err := moderation_model.FindOpenCasesByTargetRepo(ctx, repo.ID)
	if err != nil {
		return fmt.Errorf("find the article's cases: %w", err)
	}
	cases = slices.DeleteFunc(cases, func(c *moderation_model.Case) bool { return !awaitsSource(c) })
	if len(cases) == 0 {
		return nil
	}

	gitRepo, err := gitrepo.OpenRepository(ctx, repo)
	if err != nil {
		return fmt.Errorf("open the article's repository: %w", err)
	}
	defer gitRepo.Close()
	before, err := readArticleLines(ctx, gitRepo, opts.OldCommitID)
	if err != nil {
		return err
	}
	after, err := readArticleLines(ctx, gitRepo, opts.NewCommitID)
	if err != nil {
		return err
	}
	var errs []error // one case's failure doesn't keep the others from coming back
	for _, c := range cases {
		old := before
		if old == nil {
			if old, err = reportedArticleLines(ctx, gitRepo, opts.NewCommitID, c); err != nil {
				errs = append(errs, fmt.Errorf("case %d: %w", c.IssueID, err))
				continue
			}
		}
		changed, err := flaggedSectionChanged(c, old, after)
		if err == nil && changed {
			err = returnAsSourceAdded(ctx, pusher, c, old, after)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("case %d: %w", c.IssueID, err))
		}
	}
	return errors.Join(errs...)
}

// readArticleLines reads and parses the README at a commit, or returns nil when the commit or
// its README can't be read.
func readArticleLines(ctx context.Context, gitRepo *git.Repository, sha string) (*articleLines, error) {
	raw, ok, err := readArticleRevision(gitRepo, sha)
	if err != nil || !ok {
		return nil, err
	}
	return newArticleLines(raw, markdown.SourceBlocks(ctx, raw)), nil
}

// reportedArticleLines is the README the case was reported on: what a push is compared with
// when the revision before it can't be read.
func reportedArticleLines(ctx context.Context, gitRepo *git.Repository, headSHA string, c *moderation_model.Case) (*articleLines, error) {
	head, err := gitRepo.GetCommit(headSHA)
	if err != nil {
		return nil, fmt.Errorf("get commit %s: %w", headSHA, err)
	}
	reports, subs, err := caseReportsAndSubmissions(ctx, c)
	if err != nil {
		return nil, err
	}
	sha, err := reportedCommit(ctx, gitRepo, head, firstSubmission(reports, subs), subs)
	if err != nil {
		return nil, err
	}
	return readArticleLines(ctx, gitRepo, sha)
}

// flaggedSectionChanged reports whether the case's part, or a section one of its flagged
// passages is in, differs between two revisions of the README. A README that can't be read
// counts as changed when the other can: the moderator looks.
//
// A block's empty section anchor is the introduction on a passage. On a block that flags a part,
// which has neither a quote nor a range, it means that part: the case's own, compared already.
func flaggedSectionChanged(c *moderation_model.Case, before, after *articleLines) (bool, error) {
	if before == nil || after == nil {
		return before != after, nil
	}
	blocks, err := moderation_model.ParseFlaggedBlocks(c.FlaggedBlocks)
	if err != nil {
		return false, fmt.Errorf("decode flagged blocks: %w", err)
	}
	sections := []string{c.SectionAnchor}
	for _, b := range blocks {
		section := b.SectionAnchor
		if section == "" {
			if b.Quote == "" && b.SourceEnd == 0 {
				continue
			}
			section = moderation_model.SectionIntro
		}
		if !slices.Contains(sections, section) {
			sections = append(sections, section)
		}
	}
	for _, s := range sections {
		old, inOld := before.part(s)
		now, inNow := after.part(s)
		if inOld != inNow || !slices.EqualFunc(old, now, func(a, b CaseLine) bool { return a.Text == b.Text }) {
			return true, nil
		}
	}
	return false, nil
}

// returnAsSourceAdded gives the case back to its moderator as Source added, unless it was
// decided, came back or was moved to a part the push didn't change since it was read.
func returnAsSourceAdded(ctx context.Context, pusher *user_model.User, c *moderation_model.Case, before, after *articleLines) error {
	returned := false
	err := inArticleAndCaseLocks(ctx, c.TargetRepoID, c.IssueID, func(ctx context.Context) error {
		returned = false
		issue, c, err := getCaseIssue(ctx, c.IssueID)
		if err != nil {
			return err
		}
		if issue.IsClosed || !awaitsSource(c) {
			return nil
		}
		if changed, err := flaggedSectionChanged(c, before, after); err != nil || !changed {
			return err
		}
		if err := moderation_model.ReturnToModerator(ctx, c.IssueID, moderation_model.AttentionSourceAdded, timeutil.TimeStampNow()); err != nil {
			return fmt.Errorf("return to moderator: %w", err)
		}
		if err := insertAssignAudit(ctx, pusher.ID, moderation_model.ActorUser, moderation_model.AuditReturnedToModerator, c, moderation_model.AttentionSourceAdded); err != nil {
			return err
		}
		returned = true
		return nil
	})
	if err != nil {
		return err
	}
	if returned {
		issue_indexer.UpdateIssueIndexer(ctx, c.IssueID)
	}
	return nil
}
