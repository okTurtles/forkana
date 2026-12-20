// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"strings"

	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/markup/markdown"
	repo_module "code.gitea.io/gitea/modules/repository"
	"code.gitea.io/gitea/modules/setting"
	pull_service "code.gitea.io/gitea/services/pull"
	repo_service "code.gitea.io/gitea/services/repository"
	files_service "code.gitea.io/gitea/services/repository/files"
)

// RemoveSectionMessage is the message of a Remove this section commit. It is fixed: no text a
// person typed goes into the article's history.
const RemoveSectionMessage = "Remove a section after a moderation decision"

// Why Remove this section was refused. The handler answers each with a 409.
var (
	// ErrSectionGone: the case's part isn't in the article now. If the owner removed
	// it, the decision is Resolved; if its heading was renamed, Change part moves the case. An
	// earlier decision on the case can also have removed it.
	ErrSectionGone = errors.New("the section isn't in the article anymore")
	// ErrStale: the article changed while the section was being removed. Reload and decide again.
	ErrStale = errors.New("the article changed while the section was being removed")
	// ErrArticleTooLarge: the README is too large to edit here. Remove the whole article instead.
	ErrArticleTooLarge = errors.New("the article is too large to remove a section from")
)

// removeSection commits the article's README without the case's part (articleLines.part on the
// default branch's head, subsections included), as the moderation organization: it is the
// commit's doer, author and committer, so the history shows the organization, never the
// moderator (who is in the decided audit entry). The push is internal, so no hook runs
// (afterPush does the post-receive work), and branch protection is skipped: the decision
// service has checked the moderator.
//
// The caller holds the article's lock and has checked the decision. The commit is made before
// the decision's transaction and isn't undone if the transaction fails: a retry then finds the
// part gone (ErrSectionGone). It returns the commit's id.
func removeSection(ctx context.Context, c *moderation_model.Case) (string, error) {
	repo, err := repo_model.GetRepositoryByID(ctx, c.TargetRepoID)
	if err != nil {
		return "", fmt.Errorf("get case article: %w", err)
	}
	// Its author deleted the article. A moderation tombstone is the reopened case's own removal
	// (ReopenCase refuses the article's other cases), which this decision supersedes and lifts.
	if repo.IsTombstone() && !repo.IsModerationTombstone() {
		return "", ErrSectionGone
	}
	gitRepo, err := gitrepo.OpenRepository(ctx, repo)
	if err != nil {
		return "", fmt.Errorf("open the article's repository: %w", err)
	}
	defer gitRepo.Close()
	head, err := gitRepo.GetBranchCommit(repo.DefaultBranch)
	if err != nil {
		return "", fmt.Errorf("get the article's %s: %w", repo.DefaultBranch, err)
	}
	raw, name, err := readArticleOf(head)
	if errors.Is(err, errReadmeTooLarge) {
		return "", ErrArticleTooLarge // the section is there, but can't be cut here
	} else if errors.Is(err, ErrInvalidReport) {
		return "", ErrSectionGone // no README: nothing to cut
	} else if err != nil {
		return "", err
	}
	entry, err := head.GetTreeEntryByPath(name)
	if err != nil {
		return "", fmt.Errorf("get %s: %w", name, err)
	}
	lines := newArticleLines(raw, markdown.SourceBlocks(ctx, raw))
	part, ok := lines.part(c.SectionAnchor)
	if !ok || len(part) == 0 {
		return "", ErrSectionGone
	}
	content := lines.without(part[0].Number, part[len(part)-1].Number)

	org, err := user_model.GetUserByName(ctx, setting.Moderation.Org)
	if err != nil {
		return "", fmt.Errorf("get the moderation organization: %w", err)
	}
	identity := &files_service.IdentityOptions{GitUserName: org.GitName(), GitUserEmail: org.GetPlaceholderEmail()}
	resp, err := files_service.ChangeRepoFiles(ctx, repo, org, &files_service.ChangeRepoFilesOptions{
		LastCommitID: head.ID.String(),
		OldBranch:    repo.DefaultBranch,
		NewBranch:    repo.DefaultBranch,
		Message:      RemoveSectionMessage,
		Files: []*files_service.ChangeRepoFile{{
			Operation:     "update",
			TreePath:      name,
			ContentReader: strings.NewReader(content),
			SHA:           entry.ID.String(), // the README read above: refused if it changed since
		}},
		Author:               identity,
		Committer:            identity,
		InternalPush:         true,
		SkipBranchProtection: true,
	})
	if isStaleCommit(err) {
		return "", ErrStale
	} else if err != nil {
		return "", fmt.Errorf("commit the removal: %w", err)
	}
	afterPush(ctx, repo, gitRepo, org, head.ID.String(), resp.Commit.SHA)
	return resp.Commit.SHA, nil
}

// afterPush does what the post-receive hook does for a push, which an internal push skips: the
// branch's row, then the push update (change requests tested again, the feed, the indexers).
// The commit is made, so a failure here is logged, not returned.
func afterPush(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, pusher *user_model.User, oldID, newID string) {
	if err := repo_service.SyncBranchesToDB(ctx, repo.ID, pusher.ID, []string{repo.DefaultBranch}, []string{newID}, gitRepo.GetCommit); err != nil {
		log.Error("removeSection: sync branch %s of %s: %v", repo.DefaultBranch, repo.FullName(), err)
	}
	if err := repo_service.PushUpdate(&repo_module.PushUpdateOptions{
		PusherID:     pusher.ID,
		PusherName:   pusher.Name,
		RepoUserName: repo.OwnerName,
		RepoName:     repo.Name,
		RefFullName:  git.RefNameFromBranch(repo.DefaultBranch),
		OldCommitID:  oldID,
		NewCommitID:  newID,
	}); err != nil {
		log.Error("removeSection: push update of %s: %v", repo.FullName(), err)
	}
}

// isStaleCommit reports whether ChangeRepoFiles refused the commit because the README or the
// branch moved after it was read.
func isStaleCommit(err error) bool {
	if err == nil {
		return false
	}
	return files_service.IsErrCommitIDDoesNotMatch(err) || pull_service.IsErrSHADoesNotMatch(err) ||
		git.IsErrPushOutOfDate(err) || git.IsErrPushRejected(err)
}
