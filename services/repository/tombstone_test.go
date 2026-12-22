// Copyright 2025 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package repository_test

import (
	"testing"

	"code.gitea.io/gitea/models/db"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unittest"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/util"
	repo_service "code.gitea.io/gitea/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWouldBeTombstonedOnDelete(t *testing.T) {
	unittest.PrepareTestEnv(t)

	cases := []struct {
		name     string
		repoID   int64
		expected bool
	}{
		// repo 10 is the base of repo 11 in the fixtures.
		{name: "WithForks", repoID: 10, expected: true},
		{name: "WithoutForks", repoID: 11, expected: false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: c.repoID})
			got, err := repo_service.WouldBeTombstonedOnDelete(t.Context(), repo)
			require.NoError(t, err)
			assert.Equal(t, c.expected, got)
		})
	}
}

func TestTombstoneRepository(t *testing.T) {
	unittest.PrepareTestEnv(t)

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByAuthor))

	assert.True(t, repo.IsTombstone())
	assert.False(t, repo.TombstonedUnix.IsZero())

	stored := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	assert.True(t, stored.IsTombstone())
	assert.Equal(t, repo.TombstonedUnix, stored.TombstonedUnix)

	// A tombstone cannot be tombstoned again, so no warning is reported for it.
	wouldTombstone, err := repo_service.WouldBeTombstonedOnDelete(t.Context(), stored)
	require.NoError(t, err)
	assert.False(t, wouldTombstone)

	assert.Equal(t, repo_model.TombstoneByAuthor, stored.TombstoneReason)
	assert.False(t, stored.IsModerationTombstone())

	// Tombstoning is idempotent, and keeps the first reason.
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), stored, repo_model.TombstoneByModeration))
	assert.Equal(t, repo_model.TombstoneByAuthor, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10}).TombstoneReason)

	// An author's tombstone can't be lifted.
	err = repo_service.RestoreTombstonedRepository(t.Context(), stored)
	require.ErrorIs(t, err, util.ErrInvalidArgument)
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10}).IsTombstone())

	require.ErrorIs(t, repo_service.TombstoneRepository(t.Context(), unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11}), "someone"), util.ErrInvalidArgument, "an unknown reason")
	require.ErrorIs(t, repo_service.TombstoneRepository(t.Context(), stored, "someone"), util.ErrInvalidArgument, "an unknown reason, even on a tombstone")
}

func TestModerationTombstone(t *testing.T) {
	unittest.PrepareTestEnv(t)

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11})
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByModeration))
	stored := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11})
	assert.True(t, stored.IsModerationTombstone())

	require.NoError(t, repo_service.RestoreTombstonedRepository(t.Context(), stored))
	stored = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11})
	assert.False(t, stored.IsTombstone())
	assert.True(t, stored.TombstonedUnix.IsZero())
	assert.Empty(t, stored.TombstoneReason)

	// a live repository is left as it is
	require.NoError(t, repo_service.RestoreTombstonedRepository(t.Context(), stored))
	assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11}).IsTombstone())
}

func TestDeleteRepositoryTombstonesWhenForked(t *testing.T) {
	unittest.PrepareTestEnv(t)

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})

	outcome, err := repo_service.DeleteRepository(t.Context(), doer, repo, false)
	require.NoError(t, err)
	assert.Equal(t, repo_service.RepositoryTombstoned, outcome)

	// The row and the fork relation are kept so that the fork retains its ancestor.
	stored := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	assert.True(t, stored.IsTombstone())
	unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11, ForkID: 10})
}

func TestDeleteRepositoryReportsTombstoneNoOp(t *testing.T) {
	unittest.PrepareTestEnv(t)

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByAuthor))

	// Deleting a tombstone whose forks are still around changes nothing, and the caller
	// must be able to tell that apart from an effective deletion.
	outcome, err := repo_service.DeleteRepository(t.Context(), doer, repo, false)
	require.NoError(t, err)
	assert.Equal(t, repo_service.RepositoryAlreadyTombstoned, outcome)

	unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 11, ForkID: 10})
}

func TestDeleteRepositoryClaimsModerationTombstone(t *testing.T) {
	unittest.PrepareTestEnv(t)

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByModeration))

	// The author deletes the removed article too, while forks keep it a tombstone: a reversed
	// decision can't put it back any more.
	outcome, err := repo_service.DeleteRepository(t.Context(), doer, repo, false)
	require.NoError(t, err)
	assert.Equal(t, repo_service.RepositoryAlreadyTombstoned, outcome)
	stored := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	assert.Equal(t, repo_model.TombstoneByAuthor, stored.TombstoneReason)
	require.ErrorIs(t, repo_service.RestoreTombstonedRepository(t.Context(), stored), util.ErrInvalidArgument)
}

func TestDeleteRepositoryRemovesTombstoneWithoutForks(t *testing.T) {
	unittest.PrepareTestEnv(t)

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByAuthor))

	// Once the last fork is gone the tombstone has nothing left to preserve.
	require.NoError(t, repo_service.DeleteRepositoryDirectly(t.Context(), 11))

	outcome, err := repo_service.DeleteRepository(t.Context(), doer, repo, false)
	require.NoError(t, err)
	assert.Equal(t, repo_service.RepositoryDeleted, outcome)

	unittest.AssertNotExistsBean(t, &repo_model.Repository{ID: 10})
}

func TestSearchRepositoryExcludesTombstones(t *testing.T) {
	unittest.PrepareTestEnv(t)

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 10})
	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByAuthor))

	search := func(includeTombstoned bool) bool {
		repos, _, err := repo_model.SearchRepository(t.Context(), repo_model.SearchRepoOptions{
			ListOptions:       db.ListOptionsAll,
			Private:           true,
			IncludeTombstoned: includeTombstoned,
		})
		require.NoError(t, err)
		for _, r := range repos {
			if r.ID == repo.ID {
				return true
			}
		}
		return false
	}

	assert.False(t, search(false))
	assert.True(t, search(true))
}

// TestTombstoneRepositoryWithdrawsArticleInvites checks that tombstoning an article
// withdraws its pending collaborator invitations, which could no longer be answered.
func TestTombstoneRepositoryWithdrawsArticleInvites(t *testing.T) {
	unittest.PrepareTestEnv(t)

	// repo1 is an article owned by user2
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	invitee := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	require.NoError(t, repo_service.InviteArticleCollaborator(t.Context(), owner, repo, invitee, repo_model.ArticleCollaboratorRoleMaintainer))

	require.NoError(t, repo_service.TombstoneRepository(t.Context(), repo, repo_model.TombstoneByAuthor))
	unittest.AssertNotExistsBean(t, &repo_model.ArticleCollaborator{RepoID: repo.ID, UserID: invitee.ID})
	assert.ErrorIs(t, repo_service.AcceptArticleCollaboratorInvite(t.Context(), invitee, repo), repo_service.ErrArticleCollaboratorNoInvite)
}
