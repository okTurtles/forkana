// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"
	"fmt"
	"time"

	"code.gitea.io/gitea/models/db"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/util"
)

// UpdateRepositoryOwnerNames updates repository owner_names (this should only be used when the ownerName has changed case)
func UpdateRepositoryOwnerNames(ctx context.Context, ownerID int64, ownerName string) error {
	if ownerID == 0 {
		return nil
	}

	if _, err := db.GetEngine(ctx).Where("owner_id = ?", ownerID).Cols("owner_name").NoAutoTime().Update(&Repository{
		OwnerName: ownerName,
	}); err != nil {
		return err
	}

	return nil
}

// SetOwnerTombstonesByAuthor makes the owner's moderation tombstones the author's: the owner
// deleted their account, so a reversed decision must not restore them.
func SetOwnerTombstonesByAuthor(ctx context.Context, ownerID int64) error {
	_, err := db.GetEngine(ctx).
		Where("owner_id = ? AND is_tombstoned = ? AND tombstone_reason = ?", ownerID, true, TombstoneByModeration).
		Cols("tombstone_reason").NoAutoTime().
		Update(&Repository{TombstoneReason: TombstoneByAuthor})
	return err
}

// UpdateRepositoryUpdatedTime updates a repository's updated time, which renumbers articles
func UpdateRepositoryUpdatedTime(ctx context.Context, repoID int64, updateTime time.Time) error {
	_, err := db.GetEngine(ctx).Exec("UPDATE repository SET updated_unix = ? WHERE id = ?", updateTime.Unix(), repoID)
	DropArticleIndexes(ctx)
	return err
}

// UpdateRepositoryColsWithAutoTime updates repository's columns and the timestamp fields automatically
func UpdateRepositoryColsWithAutoTime(ctx context.Context, repo *Repository, colName string, moreColNames ...string) error {
	_, err := db.GetEngine(ctx).ID(repo.ID).Cols(append([]string{colName}, moreColNames...)...).Update(repo)
	DropArticleIndexes(ctx)
	return err
}

// UpdateRepositoryColsNoAutoTime updates repository's columns, doesn't change timestamp field automatically
func UpdateRepositoryColsNoAutoTime(ctx context.Context, repo *Repository, colName string, moreColNames ...string) error {
	_, err := db.GetEngine(ctx).ID(repo.ID).Cols(append([]string{colName}, moreColNames...)...).NoAutoTime().Update(repo)
	DropArticleIndexes(ctx)
	return err
}

// ErrReachLimitOfRepo represents a "ReachLimitOfRepo" kind of error.
type ErrReachLimitOfRepo struct {
	Limit int
}

// IsErrReachLimitOfRepo checks if an error is a ErrReachLimitOfRepo.
func IsErrReachLimitOfRepo(err error) bool {
	_, ok := err.(ErrReachLimitOfRepo)
	return ok
}

func (err ErrReachLimitOfRepo) Error() string {
	return fmt.Sprintf("user has reached maximum limit of repositories [limit: %d]", err.Limit)
}

func (err ErrReachLimitOfRepo) Unwrap() error {
	return util.ErrPermissionDenied
}

// ErrRepoAlreadyExist represents a "RepoAlreadyExist" kind of error.
type ErrRepoAlreadyExist struct {
	Uname string
	Name  string
}

// IsErrRepoAlreadyExist checks if an error is a ErrRepoAlreadyExist.
func IsErrRepoAlreadyExist(err error) bool {
	_, ok := err.(ErrRepoAlreadyExist)
	return ok
}

func (err ErrRepoAlreadyExist) Error() string {
	return fmt.Sprintf("repository already exists [uname: %s, name: %s]", err.Uname, err.Name)
}

func (err ErrRepoAlreadyExist) Unwrap() error {
	return util.ErrAlreadyExist
}

// ErrRepoFilesAlreadyExist represents a "RepoFilesAlreadyExist" kind of error.
type ErrRepoFilesAlreadyExist struct {
	Uname string
	Name  string
}

// IsErrRepoFilesAlreadyExist checks if an error is a ErrRepoAlreadyExist.
func IsErrRepoFilesAlreadyExist(err error) bool {
	_, ok := err.(ErrRepoFilesAlreadyExist)
	return ok
}

func (err ErrRepoFilesAlreadyExist) Error() string {
	return fmt.Sprintf("repository files already exist [uname: %s, name: %s]", err.Uname, err.Name)
}

func (err ErrRepoFilesAlreadyExist) Unwrap() error {
	return util.ErrAlreadyExist
}

// ErrRepoSubjectGloballyTaken represents a "repository subject globally taken" error
type ErrRepoSubjectGloballyTaken struct {
	Subject string
}

func IsErrRepoSubjectGloballyTaken(err error) bool {
	_, ok := err.(ErrRepoSubjectGloballyTaken)
	return ok
}

func (err ErrRepoSubjectGloballyTaken) Error() string {
	return fmt.Sprintf("repository subject is already taken globally [subject: %s]", err.Subject)
}

func (err ErrRepoSubjectGloballyTaken) Unwrap() error {
	return util.ErrAlreadyExist
}

// CheckCreateRepository check if doer could create a repository in new owner
func CheckCreateRepository(ctx context.Context, doer, owner *user_model.User, name string, overwriteOrAdopt bool) error {
	if !doer.CanCreateRepoIn(owner) {
		return ErrReachLimitOfRepo{owner.MaxRepoCreation}
	}

	if err := IsUsableRepoName(name); err != nil {
		return err
	}

	has, err := IsRepositoryModelOrDirExist(ctx, owner, name)
	if err != nil {
		return fmt.Errorf("IsRepositoryExist: %w", err)
	} else if has {
		return ErrRepoAlreadyExist{owner.Name, name}
	}

	repoPath := RepoPath(owner.Name, name)
	isExist, err := util.IsExist(repoPath)
	if err != nil {
		log.Error("Unable to check if %s exists. Error: %v", repoPath, err)
		return err
	}
	if !overwriteOrAdopt && isExist {
		return ErrRepoFilesAlreadyExist{owner.Name, name}
	}
	return nil
}

// CheckCreateRepositoryGlobalUnique checks repository creation permissions.
// Note: Repository names are validated for owner-scoped uniqueness only (via CheckCreateRepository),
// not global uniqueness. This aligns with standard Git forge behavior where multiple owners can have
// repositories with the same name (e.g., user1/myrepo and user2/myrepo can coexist).
//
// Subject uniqueness is NOT checked here because multiple users can create repositories for the
// same subject. The first-article-becomes-root logic in CreateRepositoryDirectly handles the case
// where a subject already has a root repository by automatically forking from it instead of
// creating a new root.
func CheckCreateRepositoryGlobalUnique(ctx context.Context, doer, owner *user_model.User, name, subject string, overwriteOrAdopt bool) error {
	// Run the existing validation (owner-scoped repository name uniqueness)
	return CheckCreateRepository(ctx, doer, owner, name, overwriteOrAdopt)
}

// UpdateRepoSize updates the repository size, calculating it using getDirectorySize
func UpdateRepoSize(ctx context.Context, repoID, gitSize, lfsSize int64) error {
	_, err := db.GetEngine(ctx).ID(repoID).Cols("size", "git_size", "lfs_size").NoAutoTime().Update(&Repository{
		Size:    gitSize + lfsSize,
		GitSize: gitSize,
		LFSSize: lfsSize,
	})
	return err
}
