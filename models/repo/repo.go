// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"code.gitea.io/gitea/models/db"
	"code.gitea.io/gitea/models/unit"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/base"
	"code.gitea.io/gitea/modules/cache"
	"code.gitea.io/gitea/modules/git"
	giturl "code.gitea.io/gitea/modules/git/url"
	"code.gitea.io/gitea/modules/httplib"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/markup"
	"code.gitea.io/gitea/modules/optional"
	"code.gitea.io/gitea/modules/setting"
	api "code.gitea.io/gitea/modules/structs"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"

	"xorm.io/builder"
)

// ErrUserDoesNotHaveAccessToRepo represents an error where the user doesn't has access to a given repo.
type ErrUserDoesNotHaveAccessToRepo struct {
	UserID   int64
	RepoName string
}

// IsErrUserDoesNotHaveAccessToRepo checks if an error is a ErrUserDoesNotHaveAccessToRepo.
func IsErrUserDoesNotHaveAccessToRepo(err error) bool {
	_, ok := err.(ErrUserDoesNotHaveAccessToRepo)
	return ok
}

func (err ErrUserDoesNotHaveAccessToRepo) Error() string {
	return fmt.Sprintf("user doesn't have access to repo [user_id: %d, repo_name: %s]", err.UserID, err.RepoName)
}

func (err ErrUserDoesNotHaveAccessToRepo) Unwrap() error {
	return util.ErrPermissionDenied
}

type ErrRepoIsArchived struct {
	Repo *Repository
}

func (err ErrRepoIsArchived) Error() string {
	return err.Repo.LogString() + " is archived"
}

type globalVarsStruct struct {
	validRepoNamePattern     *regexp.Regexp
	invalidRepoNamePattern   *regexp.Regexp
	multiHyphenRegex         *regexp.Regexp
	reservedRepoNames        []string
	reservedRepoNamePatterns []string
}

var globalVars = sync.OnceValue(func() *globalVarsStruct {
	return &globalVarsStruct{
		validRepoNamePattern:     regexp.MustCompile(`^[-.\w]+$`),
		invalidRepoNamePattern:   regexp.MustCompile(`[.]{2,}`),
		multiHyphenRegex:         regexp.MustCompile(`-{2,}`),
		reservedRepoNames:        []string{".", "..", "-"},
		reservedRepoNamePatterns: []string{"*.wiki", "*.git", "*.rss", "*.atom"},
	}
})

// IsUsableRepoName returns true when name is usable
func IsUsableRepoName(name string) error {
	vars := globalVars()
	if !vars.validRepoNamePattern.MatchString(name) || vars.invalidRepoNamePattern.MatchString(name) {
		// Note: usually this error is normally caught up earlier in the UI
		return db.ErrNameCharsNotAllowed{Name: name}
	}
	return db.IsUsableName(vars.reservedRepoNames, vars.reservedRepoNamePatterns, name)
}

// IsValidSSHAccessRepoName is like IsUsableRepoName, but it allows "*.wiki" because wiki repo needs to be accessed in SSH code
func IsValidSSHAccessRepoName(name string) bool {
	vars := globalVars()
	if !vars.validRepoNamePattern.MatchString(name) || vars.invalidRepoNamePattern.MatchString(name) {
		return false
	}
	return db.IsUsableName(vars.reservedRepoNames, vars.reservedRepoNamePatterns[1:], name) == nil
}

// TrustModelType defines the types of trust model for this repository
type TrustModelType int

// kinds of TrustModel
const (
	DefaultTrustModel TrustModelType = iota // default trust model
	CommitterTrustModel
	CollaboratorTrustModel
	CollaboratorCommitterTrustModel
)

// String converts a TrustModelType to a string
func (t TrustModelType) String() string {
	switch t {
	case DefaultTrustModel:
		return "default"
	case CommitterTrustModel:
		return "committer"
	case CollaboratorTrustModel:
		return "collaborator"
	case CollaboratorCommitterTrustModel:
		return "collaboratorcommitter"
	}
	return "default"
}

// ToTrustModel converts a string to a TrustModelType
func ToTrustModel(model string) TrustModelType {
	switch strings.ToLower(strings.TrimSpace(model)) {
	case "default":
		return DefaultTrustModel
	case "collaborator":
		return CollaboratorTrustModel
	case "committer":
		return CommitterTrustModel
	case "collaboratorcommitter":
		return CollaboratorCommitterTrustModel
	}
	return DefaultTrustModel
}

// RepositoryStatus defines the status of repository
type RepositoryStatus int

// all kinds of RepositoryStatus
const (
	RepositoryReady           RepositoryStatus = iota // a normal repository
	RepositoryBeingMigrated                           // repository is migrating
	RepositoryPendingTransfer                         // repository pending in ownership transfer state
	RepositoryBroken                                  // repository is in a permanently broken state
)

// Repository represents a git repository.
type Repository struct {
	ID                  int64 `xorm:"pk autoincr"`
	OwnerID             int64 `xorm:"UNIQUE(s) index"`
	OwnerName           string
	Owner               *user_model.User   `xorm:"-"`
	LowerName           string             `xorm:"UNIQUE(s) INDEX NOT NULL"`
	Name                string             `xorm:"INDEX NOT NULL"`
	SubjectID           int64              `xorm:"INDEX"`
	SubjectRelation     *Subject           `xorm:"-"`
	Description         string             `xorm:"TEXT"`
	Website             string             `xorm:"VARCHAR(2048)"`
	OriginalServiceType api.GitServiceType `xorm:"index"`
	OriginalURL         string             `xorm:"VARCHAR(2048)"`
	DefaultBranch       string
	DefaultWikiBranch   string

	NumWatches          int
	NumStars            int
	NumForks            int
	NumIssues           int
	NumClosedIssues     int
	NumOpenIssues       int `xorm:"-"`
	NumPulls            int
	NumClosedPulls      int
	NumOpenPulls        int `xorm:"-"`
	NumMilestones       int `xorm:"NOT NULL DEFAULT 0"`
	NumClosedMilestones int `xorm:"NOT NULL DEFAULT 0"`
	NumOpenMilestones   int `xorm:"-"`
	NumProjects         int `xorm:"NOT NULL DEFAULT 0"`
	NumClosedProjects   int `xorm:"NOT NULL DEFAULT 0"`
	NumOpenProjects     int `xorm:"-"`
	NumActionRuns       int `xorm:"NOT NULL DEFAULT 0"`
	NumClosedActionRuns int `xorm:"NOT NULL DEFAULT 0"`
	NumOpenActionRuns   int `xorm:"-"`

	IsPrivate  bool `xorm:"INDEX"`
	IsEmpty    bool `xorm:"INDEX"`
	IsArchived bool `xorm:"INDEX"`
	IsMirror   bool `xorm:"INDEX"`

	// IsTombstoned marks an article that its author deleted while forks still existed, or
	// that a moderation decision removed (TombstoneReason). The database row and the on-disk
	// git data are kept so that the surviving forks keep a valid ancestor, but the content is
	// no longer served.
	IsTombstoned bool `xorm:"INDEX NOT NULL DEFAULT false"`

	Status RepositoryStatus `xorm:"NOT NULL DEFAULT 0"`

	commonRenderingMetas map[string]string `xorm:"-"`

	Units           []*RepoUnit     `xorm:"-"`
	PrimaryLanguage *LanguageStat   `xorm:"-"`
	Licenses        RepoLicenseList `xorm:"-"` // Preloaded licenses for batch operations

	IsFork                          bool               `xorm:"INDEX NOT NULL DEFAULT false"`
	ForkID                          int64              `xorm:"INDEX"`
	BaseRepo                        *Repository        `xorm:"-"`
	IsTemplate                      bool               `xorm:"INDEX NOT NULL DEFAULT false"`
	TemplateID                      int64              `xorm:"INDEX"`
	Size                            int64              `xorm:"NOT NULL DEFAULT 0"`
	GitSize                         int64              `xorm:"NOT NULL DEFAULT 0"`
	LFSSize                         int64              `xorm:"NOT NULL DEFAULT 0"`
	CodeIndexerStatus               *RepoIndexerStatus `xorm:"-"`
	StatsIndexerStatus              *RepoIndexerStatus `xorm:"-"`
	IsFsckEnabled                   bool               `xorm:"NOT NULL DEFAULT true"`
	CloseIssuesViaCommitInAnyBranch bool               `xorm:"NOT NULL DEFAULT false"`
	Topics                          []string           `xorm:"TEXT JSON"`
	ObjectFormatName                string             `xorm:"VARCHAR(6) NOT NULL DEFAULT 'sha1'"`

	TrustModel TrustModelType

	// Avatar: ID(10-20)-md5(32) - must fit into 64 symbols
	Avatar string `xorm:"VARCHAR(64)"`

	CreatedUnix    timeutil.TimeStamp `xorm:"INDEX created"`
	UpdatedUnix    timeutil.TimeStamp `xorm:"INDEX updated"`
	ArchivedUnix   timeutil.TimeStamp `xorm:"DEFAULT 0"`
	TombstonedUnix timeutil.TimeStamp `xorm:"DEFAULT 0"`
	// TombstoneReason is who made the tombstone: TombstoneByAuthor or TombstoneByModeration.
	// Only a moderation tombstone can be lifted (a reversed decision).
	TombstoneReason string `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
}

// Why an article is a tombstone (Repository.TombstoneReason).
const (
	TombstoneByAuthor     = "author"     // its author deleted it while forks still existed
	TombstoneByModeration = "moderation" // a moderation decision removed the whole article
)

func init() {
	db.RegisterModel(new(Repository))
}

func RelativePath(ownerName, repoName string) string {
	return strings.ToLower(ownerName) + "/" + strings.ToLower(repoName) + ".git"
}

func RelativeWikiPath(ownerName, repoName string) string {
	return strings.ToLower(ownerName) + "/" + strings.ToLower(repoName) + ".wiki.git"
}

// RelativePath should be an unix style path like username/reponame.git
func (repo *Repository) RelativePath() string {
	return RelativePath(repo.OwnerName, repo.Name)
}

type StorageRepo string

// RelativePath should be an unix style path like username/reponame.git
func (sr StorageRepo) RelativePath() string {
	return string(sr)
}

// WikiStorageRepo returns the storage repo for the wiki
// The wiki repository should have the same object format as the code repository
func (repo *Repository) WikiStorageRepo() StorageRepo {
	return StorageRepo(RelativeWikiPath(repo.OwnerName, repo.Name))
}

// SanitizedOriginalURL returns a sanitized OriginalURL
func (repo *Repository) SanitizedOriginalURL() string {
	if repo.OriginalURL == "" {
		return ""
	}
	u, _ := util.SanitizeURL(repo.OriginalURL)
	return u
}

// text representations to be returned in SizeDetail.Name
const (
	SizeDetailNameGit = "git"
	SizeDetailNameLFS = "lfs"
)

type SizeDetail struct {
	Name string
	Size int64
}

// SizeDetails forms a struct with various size details about repository
func (repo *Repository) SizeDetails() []SizeDetail {
	sizeDetails := []SizeDetail{
		{
			Name: SizeDetailNameGit,
			Size: repo.GitSize,
		},
		{
			Name: SizeDetailNameLFS,
			Size: repo.LFSSize,
		},
	}
	return sizeDetails
}

// SizeDetailsString returns a concatenation of all repository size details as a string
func (repo *Repository) SizeDetailsString() string {
	var str strings.Builder
	sizeDetails := repo.SizeDetails()
	for _, detail := range sizeDetails {
		str.WriteString(fmt.Sprintf("%s: %s, ", detail.Name, base.FileSize(detail.Size)))
	}
	return strings.TrimSuffix(str.String(), ", ")
}

func (repo *Repository) LogString() string {
	if repo == nil {
		return "<Repository nil>"
	}
	return fmt.Sprintf("<Repository %d:%s/%s>", repo.ID, repo.OwnerName, repo.Name)
}

// IsBeingMigrated indicates that repository is being migrated
func (repo *Repository) IsBeingMigrated() bool {
	return repo.Status == RepositoryBeingMigrated
}

// IsBeingCreated indicates that repository is being migrated or forked
func (repo *Repository) IsBeingCreated() bool {
	return repo.IsBeingMigrated()
}

// IsBroken indicates that repository is broken
func (repo *Repository) IsBroken() bool {
	return repo.Status == RepositoryBroken
}

// IsTombstone indicates that the article was deleted by its author but is kept
// as a tombstone because other articles were forked from it, or was removed by a
// moderation decision. It reads the
// IsTombstoned field through a nil-safe receiver; the names differ because Go
// forbids a method and a field of the same name on one type.
func (repo *Repository) IsTombstone() bool {
	return repo != nil && repo.IsTombstoned
}

// IsModerationTombstone indicates that a moderation decision removed the article.
func (repo *Repository) IsModerationTombstone() bool {
	return repo.IsTombstone() && repo.TombstoneReason == TombstoneByModeration
}

// MarkAsBrokenEmpty marks the repo as broken and empty
// FIXME: the status "broken" and "is_empty" were abused,
// The code always set them together, no way to distinguish whether a repo is really "empty" or "broken"
func (repo *Repository) MarkAsBrokenEmpty() {
	repo.Status = RepositoryBroken
	repo.IsEmpty = true
}

// AfterLoad is invoked from XORM after setting the values of all fields of this object.
func (repo *Repository) AfterLoad() {
	repo.NumOpenIssues = repo.NumIssues - repo.NumClosedIssues
	repo.NumOpenPulls = repo.NumPulls - repo.NumClosedPulls
	repo.NumOpenMilestones = repo.NumMilestones - repo.NumClosedMilestones
	repo.NumOpenProjects = repo.NumProjects - repo.NumClosedProjects
	repo.NumOpenActionRuns = repo.NumActionRuns - repo.NumClosedActionRuns
	if repo.DefaultWikiBranch == "" {
		repo.DefaultWikiBranch = setting.Repository.DefaultBranch
	}
}

// LoadSubject loads the subject relation for the repository
func (repo *Repository) LoadSubject(ctx context.Context) error {
	if repo.SubjectID == 0 {
		return nil
	}
	if repo.SubjectRelation != nil {
		return nil
	}

	subject, err := GetSubjectByID(ctx, repo.SubjectID)
	if err != nil {
		return err
	}
	repo.SubjectRelation = subject
	return nil
}

// GetSubject returns the subject for the repository.
// Automatically loads the subject relation if needed.
// Priority: SubjectRelation.Name > Name (fallback when SubjectID == 0 or loading fails)
func (repo *Repository) GetSubject(ctx context.Context) string {
	// If subject relation is loaded, return its name
	if repo.SubjectRelation != nil {
		return repo.SubjectRelation.Name
	}

	// If no subject is assigned (SubjectID == 0), fallback to repository name
	if repo.SubjectID == 0 {
		return repo.Name
	}

	// SubjectID > 0 but SubjectRelation is nil - automatically load it
	if err := repo.LoadSubject(ctx); err == nil && repo.SubjectRelation != nil {
		return repo.SubjectRelation.Name
	} else if err != nil {
		// Log an error if loading fails, but still fall back to the repo name
		log.Error("Failed to load subject for repository %d (%s): %v", repo.ID, repo.FullName(), err)
	}

	// Fallback to repository name
	return repo.Name
}

// LoadAttributes loads attributes of the repository.
func (repo *Repository) LoadAttributes(ctx context.Context) error {
	// Load owner
	if err := repo.LoadOwner(ctx); err != nil {
		return fmt.Errorf("load owner: %w", err)
	}

	// Load primary language
	stats := make(LanguageStatList, 0, 1)
	if err := db.GetEngine(ctx).
		Where("`repo_id` = ? AND `is_primary` = ? AND `language` != ?", repo.ID, true, "other").
		Find(&stats); err != nil {
		return fmt.Errorf("find primary languages: %w", err)
	}
	stats.LoadAttributes()
	for _, st := range stats {
		if st.RepoID == repo.ID {
			repo.PrimaryLanguage = st
			break
		}
	}
	return nil
}

// FullName returns the repository full name
func (repo *Repository) FullName() string {
	return repo.OwnerName + "/" + repo.Name
}

// HTMLURL returns the repository HTML URL
func (repo *Repository) HTMLURL(ctxs ...context.Context) string {
	// FIXME: this HTMLURL is still used in mail templates, so the "ctx" is not provided.
	ctx := util.OptionalArg(ctxs, context.TODO())
	// the link must resolve the article index on ctx: a caller inside a transaction
	// would otherwise have it read on a second connection, which blocks until the
	// transaction it is nested in commits
	return httplib.MakeAbsoluteURL(ctx, repo.LinkCtx(ctx))
}

// CommitLink returns a link to the given commit ID: the article view's "version" query
// parameter for an article, the repository commit route for a repository without a
// subject. It does not check whether the ID actually exists. Callers that have a ctx should
// pass it, for the same reasons as LinkCtx.
func (repo *Repository) CommitLink(commitID string, ctxs ...context.Context) string {
	ctx := util.OptionalArg(ctxs, context.TODO())
	return repo.commitLink(ctx, commitID)
}

// commitLink is CommitLink resolved against ctx, which the article index lookup of the
// link must run on. See LinkCtx.
func (repo *Repository) commitLink(ctx context.Context, commitID string) string {
	if git.IsEmptyCommitID(commitID) {
		return ""
	}
	// A repository without a subject has no article view, its repository route serves
	// the commit (see Link).
	if repo.SubjectID == 0 {
		return repo.OperationsLink() + "/commit/" + url.PathEscape(commitID)
	}
	// The article view has no "/commit/{sha}" route: it selects a version through the
	// "version" query parameter.
	return repo.articleLink(ctx) + "?version=" + url.QueryEscape(commitID)
}

// CommitHTMLURL returns the absolute URL of CommitLink: the article view at the given
// commit ID for an article, the repository commit route for a repository without a
// subject.
// It does not check whether the ID actually exists.
func (repo *Repository) CommitHTMLURL(commitID string, ctxs ...context.Context) string {
	// FIXME: like HTMLURL, this is also used from mail templates, so the "ctx" is optional.
	ctx := util.OptionalArg(ctxs, context.TODO())
	link := repo.commitLink(ctx, commitID)
	if link == "" {
		return ""
	}
	return httplib.MakeAbsoluteURL(ctx, link)
}

// APIURL returns the repository API URL
func (repo *Repository) APIURL() string {
	return setting.AppURL + "api/v1/repos/" + url.PathEscape(repo.OwnerName) + "/" + url.PathEscape(repo.Name)
}

// GetCommitsCountCacheKey returns cache key used for commits count caching.
func (repo *Repository) GetCommitsCountCacheKey(contextName string, isRef bool) string {
	var prefix string
	if isRef {
		prefix = "ref"
	} else {
		prefix = "commit"
	}
	return fmt.Sprintf("commits-count-%d-%s-%s", repo.ID, prefix, contextName)
}

// LoadUnits loads repo units into repo.Units
func (repo *Repository) LoadUnits(ctx context.Context) (err error) {
	if repo.Units != nil {
		return nil
	}

	repo.Units, err = getUnitsByRepoID(ctx, repo.ID)
	if log.IsTrace() {
		unitTypeStrings := make([]string, len(repo.Units))
		for i, unit := range repo.Units {
			unitTypeStrings[i] = unit.Type.LogString()
		}
		log.Trace("repo.Units, ID=%d, Types: [%s]", repo.ID, strings.Join(unitTypeStrings, ", "))
	}

	return err
}

// UnitEnabled if this repository has the given unit enabled
func (repo *Repository) UnitEnabled(ctx context.Context, tp unit.Type) bool {
	if err := repo.LoadUnits(ctx); err != nil {
		log.Warn("Error loading repository (ID: %d) units: %s", repo.ID, err.Error())
	}
	for _, unit := range repo.Units {
		if unit.Type == tp {
			return true
		}
	}
	return false
}

// MustGetUnit always returns a RepoUnit object
func (repo *Repository) MustGetUnit(ctx context.Context, tp unit.Type) *RepoUnit {
	ru, err := repo.GetUnit(ctx, tp)
	if err == nil {
		return ru
	}

	switch tp {
	case unit.TypeExternalWiki:
		return &RepoUnit{
			Type:   tp,
			Config: new(ExternalWikiConfig),
		}
	case unit.TypeExternalTracker:
		return &RepoUnit{
			Type:   tp,
			Config: new(ExternalTrackerConfig),
		}
	case unit.TypePullRequests:
		return &RepoUnit{
			Type:   tp,
			Config: new(PullRequestsConfig),
		}
	case unit.TypeIssues:
		return &RepoUnit{
			Type:   tp,
			Config: new(IssuesConfig),
		}
	case unit.TypeActions:
		return &RepoUnit{
			Type:   tp,
			Config: new(ActionsConfig),
		}
	case unit.TypeProjects:
		cfg := new(ProjectsConfig)
		cfg.ProjectsMode = ProjectsModeNone
		return &RepoUnit{
			Type:   tp,
			Config: cfg,
		}
	}

	return &RepoUnit{
		Type:   tp,
		Config: new(UnitConfig),
	}
}

// GetUnit returns a RepoUnit object
func (repo *Repository) GetUnit(ctx context.Context, tp unit.Type) (*RepoUnit, error) {
	if err := repo.LoadUnits(ctx); err != nil {
		return nil, err
	}
	for _, unit := range repo.Units {
		if unit.Type == tp {
			return unit, nil
		}
	}
	return nil, ErrUnitTypeNotExist{tp}
}

// LoadOwner loads owner user
func (repo *Repository) LoadOwner(ctx context.Context) (err error) {
	if repo.Owner != nil {
		return nil
	}

	repo.Owner, err = user_model.GetUserByID(ctx, repo.OwnerID)
	return err
}

// MustOwner always returns a valid *user_model.User object to avoid
// conceptually impossible error handling.
// It creates a fake object that contains error details
// when error occurs.
func (repo *Repository) MustOwner(ctx context.Context) *user_model.User {
	if err := repo.LoadOwner(ctx); err != nil {
		return &user_model.User{
			Name:     "error",
			FullName: err.Error(),
		}
	}

	return repo.Owner
}

func (repo *Repository) composeCommonMetas(ctx context.Context) map[string]string {
	if len(repo.commonRenderingMetas) == 0 {
		metas := map[string]string{
			"user":     repo.OwnerName,
			"repo":     repo.GetSubject(ctx), // Use subject name for URL generation
			"reponame": repo.Name,            // Actual repository name for cross-reference matching
		}
		// a repository without a subject has no article url (see LinkCtx), so the markup
		// renderers link its own references to its repository route instead (#274)
		if repo.SubjectID == 0 {
			metas["nosubject"] = "true"
		}

		unitExternalTracker, err := repo.GetUnit(ctx, unit.TypeExternalTracker)
		if err == nil {
			metas["format"] = unitExternalTracker.ExternalTrackerConfig().ExternalTrackerFormat
			switch unitExternalTracker.ExternalTrackerConfig().ExternalTrackerStyle {
			case markup.IssueNameStyleAlphanumeric:
				metas["style"] = markup.IssueNameStyleAlphanumeric
			case markup.IssueNameStyleRegexp:
				metas["style"] = markup.IssueNameStyleRegexp
				metas["regexp"] = unitExternalTracker.ExternalTrackerConfig().ExternalTrackerRegexpPattern
			default:
				metas["style"] = markup.IssueNameStyleNumeric
			}
		}

		repo.MustOwner(ctx)
		if repo.Owner.IsOrganization() {
			teams := make([]string, 0, 5)
			_ = db.GetEngine(ctx).Table("team_repo").
				Join("INNER", "team", "team.id = team_repo.team_id").
				Where("team_repo.repo_id = ?", repo.ID).
				Select("team.lower_name").
				OrderBy("team.lower_name").
				Find(&teams)
			metas["teams"] = "," + strings.Join(teams, ",") + ","
			metas["org"] = strings.ToLower(repo.OwnerName)
		}

		repo.commonRenderingMetas = metas
	}
	return repo.commonRenderingMetas
}

// ComposeCommentMetas composes a map of metas for properly rendering comments or comment-like contents (commit message)
func (repo *Repository) ComposeCommentMetas(ctx context.Context) map[string]string {
	metas := maps.Clone(repo.composeCommonMetas(ctx))
	metas["markdownNewLineHardBreak"] = strconv.FormatBool(setting.Markdown.RenderOptionsComment.NewLineHardBreak)
	metas["markupAllowShortIssuePattern"] = strconv.FormatBool(setting.Markdown.RenderOptionsComment.ShortIssuePattern)
	return metas
}

// ComposeWikiMetas composes a map of metas for properly rendering wikis
func (repo *Repository) ComposeWikiMetas(ctx context.Context) map[string]string {
	// does wiki need the "teams" and "org" from common metas?
	metas := maps.Clone(repo.composeCommonMetas(ctx))
	metas["markdownNewLineHardBreak"] = strconv.FormatBool(setting.Markdown.RenderOptionsWiki.NewLineHardBreak)
	metas["markupAllowShortIssuePattern"] = strconv.FormatBool(setting.Markdown.RenderOptionsWiki.ShortIssuePattern)
	return metas
}

// ComposeRepoFileMetas composes a map of metas for properly rendering documents (repo files)
func (repo *Repository) ComposeRepoFileMetas(ctx context.Context) map[string]string {
	// does document(file) need the "teams" and "org" from common metas?
	metas := maps.Clone(repo.composeCommonMetas(ctx))
	metas["markdownNewLineHardBreak"] = strconv.FormatBool(setting.Markdown.RenderOptionsRepoFile.NewLineHardBreak)
	metas["markupAllowShortIssuePattern"] = strconv.FormatBool(setting.Markdown.RenderOptionsRepoFile.ShortIssuePattern)
	return metas
}

// GetBaseRepo populates repo.BaseRepo for a fork repository and
// returns an error on failure (NOTE: no error is returned for
// non-fork repositories, and BaseRepo will be left untouched)
func (repo *Repository) GetBaseRepo(ctx context.Context) (err error) {
	if !repo.IsFork {
		return nil
	}

	if repo.BaseRepo != nil {
		return nil
	}
	repo.BaseRepo, err = GetRepositoryByID(ctx, repo.ForkID)
	return err
}

// IsGenerated returns whether _this_ repository was generated from a template
func (repo *Repository) IsGenerated() bool {
	return repo.TemplateID != 0
}

// RepoPath returns repository path by given user and repository name.
func RepoPath(userName, repoName string) string { //revive:disable-line:exported
	return filepath.Join(user_model.UserPath(userName), strings.ToLower(repoName)+".git")
}

// RepoPath returns the repository path
func (repo *Repository) RepoPath() string {
	return RepoPath(repo.OwnerName, repo.Name)
}

// Link returns the repository relative url for viewing articles,
// /subject/{subject}/{owner}. A tombstone keeps its article url, so the deletion notice
// is served where the article used to be. A repository without a subject (e.g. created
// through the API without one) has no place in the subject hierarchy, whose routes only
// resolve subject names, so it links to its repository route, OperationsLink (#274).
func (repo *Repository) Link() string {
	return repo.LinkCtx(context.Background())
}

// LinkCtx is Link resolved against ctx, which read-only paths should prefer: the
// article index is then read through the request's article index cache, so a page
// rendering many links resolves the indexes of each owner once instead of once per
// link. A path that has just written a repository must keep using Link, unless the
// write dropped the owner's cached indexes.
func (repo *Repository) LinkCtx(ctx context.Context) string {
	if repo.SubjectID == 0 {
		return repo.OperationsLink()
	}
	return repo.articleLink(ctx)
}

// SubjectLink returns the url of the subject page, /subject/{subject}; an article's url
// (articleLink) extends it.
func SubjectLink(subjectName string) string {
	return setting.AppSubURL + "/subject/" + url.PathEscape(subjectName)
}

// articleLink returns the article view url of this repository, which must have a
// subject: /subject/{subject}/{owner}. When the owner holds several articles for the
// subject, the ones past the first are addressed by appending their article index.
func (repo *Repository) articleLink(ctx context.Context) string {
	link := SubjectLink(repo.GetSubject(ctx)) + "/" + url.PathEscape(repo.OwnerName)
	// The suffix follows the position alone. Archived and deleted articles are the
	// usual ones to sit past the first position, but nothing stops an owner from
	// holding several active articles for a subject, and two of them sharing this url
	// would leave one of them unreachable.
	if index := repo.ArticleIndex(ctx); index > 1 {
		link += "/" + strconv.Itoa(index)
	}
	return link
}

// OperationsLink returns the repository relative url for repository operations
// This is used for file editing, forking, settings, and other repository management operations
// It always uses the repository name, not the subject name
func (repo *Repository) OperationsLink() string {
	return setting.AppSubURL + "/" + url.PathEscape(repo.OwnerName) + "/" + url.PathEscape(repo.Name)
}

// ComposeCompareURL returns the repository comparison URL
func (repo *Repository) ComposeCompareURL(oldCommitID, newCommitID string) string {
	return fmt.Sprintf("%s/%s/compare/%s...%s", url.PathEscape(repo.OwnerName), url.PathEscape(repo.Name), util.PathEscapeSegments(oldCommitID), util.PathEscapeSegments(newCommitID))
}

func (repo *Repository) ComposeBranchCompareURL(baseRepo *Repository, branchName string) string {
	if baseRepo == nil {
		baseRepo = repo
	}
	var cmpBranchEscaped string
	if repo.ID != baseRepo.ID {
		cmpBranchEscaped = fmt.Sprintf("%s/%s:", url.PathEscape(repo.OwnerName), url.PathEscape(repo.Name))
	}
	cmpBranchEscaped = fmt.Sprintf("%s%s", cmpBranchEscaped, util.PathEscapeSegments(branchName))
	return fmt.Sprintf("%s/compare/%s...%s", baseRepo.Link(), util.PathEscapeSegments(baseRepo.DefaultBranch), cmpBranchEscaped)
}

// IsOwnedBy returns true when user owns this repository
func (repo *Repository) IsOwnedBy(userID int64) bool {
	return repo.OwnerID == userID
}

// CanCreateBranch returns true if repository meets the requirements for creating new branches.
func (repo *Repository) CanCreateBranch() bool {
	return !repo.IsMirror
}

// CanEnablePulls returns true if repository meets the requirements of accepting pulls.
func (repo *Repository) CanEnablePulls() bool {
	return !repo.IsMirror && !repo.IsEmpty
}

// AllowsPulls returns true if repository meets the requirements of accepting pulls and has them enabled.
func (repo *Repository) AllowsPulls(ctx context.Context) bool {
	return repo.CanEnablePulls() && repo.UnitEnabled(ctx, unit.TypePullRequests)
}

// CanEnableEditor returns true if repository meets the requirements of web editor.
// FIXME: most CanEnableEditor calls should be replaced with CanContentChange
// And all other like CanCreateBranch / CanEnablePulls should also be updated
func (repo *Repository) CanEnableEditor() bool {
	return repo.CanContentChange()
}

func (repo *Repository) CanContentChange() bool {
	return !repo.IsMirror && !repo.IsArchived
}

// DescriptionHTML does special handles to description and return HTML string.
func (repo *Repository) DescriptionHTML(ctx context.Context) template.HTML {
	desc, err := markup.PostProcessDescriptionHTML(markup.NewRenderContext(ctx), repo.Description)
	if err != nil {
		log.Error("Failed to render description for %s (ID: %d): %v", repo.Name, repo.ID, err)
		return template.HTML(markup.SanitizeDescription(repo.Description))
	}
	return template.HTML(markup.SanitizeDescription(desc))
}

// CloneLink represents different types of clone URLs of repository.
type CloneLink struct {
	SSH   string
	HTTPS string
	Tea   string
}

// ComposeHTTPSCloneURL returns HTTPS clone URL based on the given owner and repository name.
func ComposeHTTPSCloneURL(ctx context.Context, owner, repo string) string {
	return fmt.Sprintf("%s%s/%s.git", httplib.GuessCurrentAppURL(ctx), url.PathEscape(owner), url.PathEscape(repo))
}

// ComposeSSHCloneURL returns SSH clone URL based on the given owner and repository name.
func ComposeSSHCloneURL(doer *user_model.User, ownerName, repoName string) string {
	sshUser := setting.SSH.User
	sshDomain := setting.SSH.Domain

	if sshUser == "(DOER_USERNAME)" {
		// Some users use SSH reverse-proxy and need to use the current signed-in username as the SSH user
		// to make the SSH reverse-proxy could prepare the user's public keys ahead.
		// For most cases we have the correct "doer", then use it as the SSH user.
		// If we can't get the doer, then use the built-in SSH user.
		if doer != nil {
			sshUser = doer.Name
		} else {
			sshUser = setting.SSH.BuiltinServerUser
		}
	}

	// non-standard port, it must use full URI
	if setting.SSH.Port != 22 {
		sshHost := net.JoinHostPort(sshDomain, strconv.Itoa(setting.SSH.Port))
		return fmt.Sprintf("ssh://%s@%s/%s/%s.git", sshUser, sshHost, url.PathEscape(ownerName), url.PathEscape(repoName))
	}

	// for standard port, it can use a shorter URI (without the port)
	sshHost := sshDomain
	if ip := net.ParseIP(sshHost); ip != nil && ip.To4() == nil {
		sshHost = "[" + sshHost + "]" // for IPv6 address, wrap it with brackets
	}
	if setting.Repository.UseCompatSSHURI {
		return fmt.Sprintf("ssh://%s@%s/%s/%s.git", sshUser, sshHost, url.PathEscape(ownerName), url.PathEscape(repoName))
	}
	return fmt.Sprintf("%s@%s:%s/%s.git", sshUser, sshHost, url.PathEscape(ownerName), url.PathEscape(repoName))
}

// ComposeTeaCloneCommand returns Tea CLI clone command based on the given owner and repository name.
func ComposeTeaCloneCommand(ctx context.Context, owner, repo string) string {
	return fmt.Sprintf("tea clone %s/%s", url.PathEscape(owner), url.PathEscape(repo))
}

func (repo *Repository) cloneLink(ctx context.Context, doer *user_model.User, repoPathName string) *CloneLink {
	return &CloneLink{
		SSH:   ComposeSSHCloneURL(doer, repo.OwnerName, repoPathName),
		HTTPS: ComposeHTTPSCloneURL(ctx, repo.OwnerName, repoPathName),
		Tea:   ComposeTeaCloneCommand(ctx, repo.OwnerName, repoPathName),
	}
}

// CloneLink returns clone URLs of repository.
func (repo *Repository) CloneLink(ctx context.Context, doer *user_model.User) (cl *CloneLink) {
	return repo.cloneLink(ctx, doer, repo.Name)
}

func (repo *Repository) CloneLinkGeneral(ctx context.Context) (cl *CloneLink) {
	return repo.cloneLink(ctx, nil /* no doer, use a general git user */, repo.Name)
}

// GetOriginalURLHostname returns the hostname of a URL or the URL
func (repo *Repository) GetOriginalURLHostname() string {
	u, err := url.Parse(repo.OriginalURL)
	if err != nil {
		return repo.OriginalURL
	}

	return u.Host
}

// GetTrustModel will get the TrustModel for the repo or the default trust model
func (repo *Repository) GetTrustModel() TrustModelType {
	trustModel := repo.TrustModel
	if trustModel == DefaultTrustModel {
		trustModel = ToTrustModel(setting.Repository.Signing.DefaultTrustModel)
		if trustModel == DefaultTrustModel {
			return CollaboratorTrustModel
		}
	}
	return trustModel
}

// MustNotBeArchived returns ErrRepoIsArchived if the repo is archived
func (repo *Repository) MustNotBeArchived() error {
	if repo.IsArchived {
		return ErrRepoIsArchived{Repo: repo}
	}
	return nil
}

// __________                           .__  __
// \______   \ ____ ______   ____  _____|__|/  |_  ___________ ___.__.
//  |       _// __ \\____ \ /  _ \/  ___/  \   __\/  _ \_  __ <   |  |
//  |    |   \  ___/|  |_> >  <_> )___ \|  ||  | (  <_> )  | \/\___  |
//  |____|_  /\___  >   __/ \____/____  >__||__|  \____/|__|   / ____|
//         \/     \/|__|              \/                       \/

// ErrRepoNotExist represents a "RepoNotExist" kind of error.
type ErrRepoNotExist struct {
	ID        int64
	UID       int64
	OwnerName string
	Name      string
}

// IsErrRepoNotExist checks if an error is a ErrRepoNotExist.
func IsErrRepoNotExist(err error) bool {
	_, ok := err.(ErrRepoNotExist)
	return ok
}

func (err ErrRepoNotExist) Error() string {
	return fmt.Sprintf("repository does not exist [id: %d, uid: %d, owner_name: %s, name: %s]",
		err.ID, err.UID, err.OwnerName, err.Name)
}

// Unwrap unwraps this error as a ErrNotExist error
func (err ErrRepoNotExist) Unwrap() error {
	return util.ErrNotExist
}

// ErrRepoWithSubjectNotExist represents a "RepoWithSubjectNotExist" kind of error.
// This error is returned when no repository is found for a given subject.
type ErrRepoWithSubjectNotExist struct {
	Subject string
}

// IsErrRepoWithSubjectNotExist checks if an error is a ErrRepoWithSubjectNotExist.
func IsErrRepoWithSubjectNotExist(err error) bool {
	_, ok := err.(ErrRepoWithSubjectNotExist)
	return ok
}

func (err ErrRepoWithSubjectNotExist) Error() string {
	return fmt.Sprintf("repository with subject does not exist [subject: %s]", err.Subject)
}

// Unwrap unwraps this error as a ErrNotExist error
func (err ErrRepoWithSubjectNotExist) Unwrap() error {
	return util.ErrNotExist
}

// ErrRootArticleAlreadyExists represents an error when trying to create a root article
// for a subject that already has one. This is used to signal that the creation should
// be converted to a fork operation.
type ErrRootArticleAlreadyExists struct {
	SubjectID  int64
	RootRepoID int64
}

// IsErrRootArticleAlreadyExists checks if an error is a ErrRootArticleAlreadyExists.
func IsErrRootArticleAlreadyExists(err error) bool {
	_, ok := err.(ErrRootArticleAlreadyExists)
	return ok
}

func (err ErrRootArticleAlreadyExists) Error() string {
	return fmt.Sprintf("root article already exists for subject [subject_id: %d, root_repo_id: %d]", err.SubjectID, err.RootRepoID)
}

// GetRepositoryByOwnerAndName returns the repository by given owner name and repo name
func GetRepositoryByOwnerAndName(ctx context.Context, ownerName, repoName string) (*Repository, error) {
	var repo Repository
	has, err := db.GetEngine(ctx).Table("repository").Select("repository.*").
		Join("INNER", "`user`", "`user`.id = repository.owner_id").
		Where("repository.lower_name = ?", strings.ToLower(repoName)).
		And("`user`.lower_name = ?", strings.ToLower(ownerName)).
		Get(&repo)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrRepoNotExist{ID: 0, UID: 0, OwnerName: ownerName, Name: repoName}
	}
	return &repo, nil
}

// GetRepositoryByName returns the repository by given name under user if exists.
func GetRepositoryByName(ctx context.Context, ownerID int64, name string) (*Repository, error) {
	var repo Repository
	has, err := db.GetEngine(ctx).
		Where("`owner_id`=?", ownerID).
		And("`lower_name`=?", strings.ToLower(name)).
		NoAutoCondition().
		Get(&repo)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrRepoNotExist{ID: 0, UID: ownerID, OwnerName: "", Name: name}
	}
	return &repo, err
}

// GetPublicRepositoryBySubject returns the first public repository with the given subject name.
// This function searches across all owners and prioritizes non-empty repositories first,
// then root repositories (non-forks) to ensure the first person to create content
// becomes the owner of the original version (first bubble).
func GetPublicRepositoryBySubject(ctx context.Context, subjectName string) (*Repository, error) {
	// First, get the subject by name
	subject, err := GetSubjectByName(ctx, subjectName)
	if err != nil {
		return nil, err
	}

	// Find the first public repository with this subject_id
	// Priority order:
	// 1. Live repos (is_tombstoned=false), so a tombstone never stands in for the subject
	// 2. Non-empty repos (is_empty=false)
	// 3. Root repos (is_fork=false)
	// 4. Most recently updated
	var repo Repository
	has, err := db.GetEngine(ctx).
		Where("`subject_id`=?", subject.ID).
		And("`is_private`=?", false).
		OrderBy("`is_tombstoned` ASC, `is_empty` ASC, `is_fork` ASC, `updated_unix` DESC").
		NoAutoCondition().
		Get(&repo)

	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrRepoWithSubjectNotExist{Subject: subjectName}
	}

	// Load the subject relation
	repo.SubjectRelation = subject

	return &repo, nil
}

// GetSubjectRootRepository returns the root (non-fork, non-empty) repository for a given subject ID.
// This function finds the first non-fork, non-empty repository created for the subject, ordered by creation time.
// Only non-empty repositories are considered as roots because the first-article-becomes-root logic
// should only trigger when a user commits content, not when they create an empty repository.
// Returns ErrRepoNotExist if no root repository exists for the subject.
func GetSubjectRootRepository(ctx context.Context, subjectID int64) (*Repository, error) {
	return GetSubjectRootRepositoryExcluding(ctx, subjectID, 0)
}

// GetSubjectRootRepositoryExcluding returns the root (non-fork, non-empty) repository for a given subject ID,
// excluding a specific repository ID from the search.
// This is used by the first-article-becomes-root logic to check if there's already a root repository
// BEFORE the current repository became non-empty. By excluding the current repository, we can determine
// if another repository was the first to have content committed.
// Returns ErrRepoNotExist if no root repository exists for the subject (excluding the specified repo).
func GetSubjectRootRepositoryExcluding(ctx context.Context, subjectID, excludeRepoID int64) (*Repository, error) {
	var repo Repository
	sess := db.GetEngine(ctx).
		Where("subject_id = ?", subjectID).
		And("is_fork = ?", false).
		And("is_empty = ?", false)

	if excludeRepoID > 0 {
		sess = sess.And("id != ?", excludeRepoID)
	}

	has, err := sess.OrderBy("created_unix ASC").Get(&repo)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, ErrRepoNotExist{ID: 0, UID: 0, OwnerName: "", Name: ""}
	}

	return &repo, nil
}

// articleOrderBy is the order in which an owner's repositories for one subject are
// numbered. The first one is what the subject vanity url "/subject/{subject}/{owner}"
// resolves to, so it carries article index 1, and every further one is addressed by
// appending its index to that url. Tombstones sort last: a deleted article must never
// stand in for one the owner can still show, but it keeps an address of its own.
const articleOrderBy = "repository.is_tombstoned ASC, repository.is_archived ASC, repository.updated_unix DESC, repository.id DESC"

// findArticlesByOwnerAndSubjectID returns every repository the owner holds for the
// subject, in article index order.
func findArticlesByOwnerAndSubjectID(ctx context.Context, ownerName string, subjectID int64) ([]*Repository, error) {
	var repos []*Repository
	err := db.GetEngine(ctx).Table("repository").Select("repository.*").
		Join("INNER", "`user`", "`user`.id = repository.owner_id").
		Where("repository.subject_id = ?", subjectID).
		And("`user`.lower_name = ?", strings.ToLower(ownerName)).
		OrderBy(articleOrderBy).
		NoAutoCondition().
		Find(&repos)
	if err != nil {
		return nil, err
	}
	return repos, nil
}

// GetRepositoryByOwnerAndSubject returns a repository by owner name and subject name.
// This function returns the specific user's repository (whether it's a root or fork).
// An owner can hold several repositories for the same subject once older ones are
// archived, so the most recently updated active one wins; archived ones are only
// returned when the owner has no active repository left for the subject.
func GetRepositoryByOwnerAndSubject(ctx context.Context, ownerName, subjectName string) (*Repository, error) {
	// it is article index 1 by definition, so it shares the lookup rather than repeating
	// the article order; an owner holds only a handful of articles per subject
	return GetRepositoryByOwnerSubjectAndIndex(ctx, ownerName, subjectName, 1)
}

// GetArticleByOwnerAndSubject is GetRepositoryByOwnerAndSubject for a subject already loaded:
// the owner's article the subject's link opens, without looking the subject up again (#158:
// the subject search reads several articles of one subject).
func GetArticleByOwnerAndSubject(ctx context.Context, ownerName string, subject *Subject) (*Repository, error) {
	return getRepositoryByOwnerSubjectIndex(ctx, ownerName, subject, subject.Name, 1)
}

// GetRepositoryByOwnerSubjectAndIndex returns the index-th (1-based) repository the owner
// holds for the subject. Index 1 is what GetRepositoryByOwnerAndSubject returns, so
// higher indexes address the owner's remaining, normally archived, articles.
func GetRepositoryByOwnerSubjectAndIndex(ctx context.Context, ownerName, subjectName string, index int) (*Repository, error) {
	subject, err := GetSubjectByName(ctx, subjectName)
	if err != nil {
		return nil, err
	}
	return getRepositoryByOwnerSubjectIndex(ctx, ownerName, subject, subjectName, index)
}

// getRepositoryByOwnerSubjectIndex is the index-th (1-based) article the owner holds for the
// loaded subject; subjectName names it in the not-found error, as the caller was given it.
func getRepositoryByOwnerSubjectIndex(ctx context.Context, ownerName string, subject *Subject, subjectName string, index int) (*Repository, error) {
	repos, err := findArticlesByOwnerAndSubjectID(ctx, ownerName, subject.ID)
	if err != nil {
		return nil, err
	}
	if index < 1 || index > len(repos) {
		return nil, ErrRepoNotExist{ID: 0, UID: 0, OwnerName: ownerName, Name: subjectName}
	}

	repo := repos[index-1]
	repo.SubjectRelation = subject

	return repo, nil
}

// ArticleIndex returns the 1-based position of this repository among its owner's
// repositories for its subject, which is the trailing segment of its article url.
// It is 1 for the article the subject vanity url resolves to, which carries no
// trailing segment.
// The position depends on the owner's other articles for the subject, so it is never
// kept on the repository: archiving or deleting any of them renumbers the rest. It is
// instead resolved for all of the owner's articles at once, cached for the duration of
// the request, and dropped again by every write that can renumber them.
func (repo *Repository) ArticleIndex(ctx context.Context) int {
	// a repository that is not stored yet has no siblings to be numbered against
	if repo.SubjectID == 0 || repo.ID == 0 {
		return 1
	}

	indexes, err := articleIndexesOfOwner(ctx, repo.OwnerName)
	if err != nil {
		log.Error("Failed to load article indexes of %s: %v", repo.OwnerName, err)
		return 1
	}
	if index := indexes[repo.ID]; index > 0 {
		return index
	}
	// index 1 is the vanity url, which resolves to the owner's current article rather than
	// this one, so a miss (e.g. a renumbering write that did not drop the cache) is logged
	log.Warn("Repository %d (%s) is missing from the article indexes of %s, falling back to index 1", repo.ID, repo.FullName(), repo.OwnerName)
	return 1
}

// articleIndexesCacheGroup is the context cache group holding one map of article
// indexes per owner, keyed by their lower case name.
const articleIndexesCacheGroup = "repo_article_indexes"

// articleIndexesOfOwner returns the article index of every subject-bound repository
// the owner holds, keyed by repository id. The whole map is read in one query, so a
// page that links to many of the owner's articles pays for one query rather than one
// per link, and it is served from the context cache for the rest of the request.
func articleIndexesOfOwner(ctx context.Context, ownerName string) (map[int64]int, error) {
	return cache.GetWithContextCache(ctx, articleIndexesCacheGroup, strings.ToLower(ownerName), loadArticleIndexesOfOwner)
}

// DropArticleIndexes drops the cached article indexes. Every write that can renumber them
// must call it, because the index of an article follows the rows of its siblings rather
// than its own: inserting, deleting or transferring a subject-bound repository, and any
// update of the columns of articleOrderBy, which includes the updated_unix that xorm bumps
// on every update made without NoAutoTime.
// The indexes of every owner are dropped, not just those of the written repository's
// owner: a transfer renumbers two owners, and some writers only know the repository id.
// Writes are rare within a request, so reloading the indexes costs at most a query per
// owner linked to afterwards.
func DropArticleIndexes(ctx context.Context) {
	if c := cache.GetContextCache(ctx); c != nil {
		c.DeleteGroup(articleIndexesCacheGroup)
	}
}

func loadArticleIndexesOfOwner(ctx context.Context, lowerOwnerName string) (map[int64]int, error) {
	var repos []*Repository
	err := db.GetEngine(ctx).Table("repository").Select("repository.id, repository.subject_id").
		Join("INNER", "`user`", "`user`.id = repository.owner_id").
		Where("repository.subject_id > 0").
		And("`user`.lower_name = ?", lowerOwnerName).
		// the articles of one subject sit next to each other in article index order,
		// so one pass numbers every subject of the owner
		OrderBy("repository.subject_id ASC, " + articleOrderBy).
		NoAutoCondition().
		Find(&repos)
	if err != nil {
		return nil, err
	}

	indexes := make(map[int64]int, len(repos))
	var subjectID int64
	index := 0
	for _, r := range repos {
		if r.SubjectID != subjectID {
			subjectID, index = r.SubjectID, 0
		}
		index++
		indexes[r.ID] = index
	}
	return indexes, nil
}

// GetActiveRepositoryByOwnerIDAndSubjectID returns the owner's active (non-archived)
// repository for the given subject ID. Returns nil if the owner has none, including
// when all of their repositories for the subject are archived: an archived article is
// read-only and does not occupy the owner's slot for the subject.
func GetActiveRepositoryByOwnerIDAndSubjectID(ctx context.Context, ownerID, subjectID int64) (*Repository, error) {
	var repo Repository
	has, err := db.GetEngine(ctx).
		Where("owner_id = ?", ownerID).
		And("subject_id = ?", subjectID).
		And("is_archived = ?", false).
		// Same tie-break as GetRepositoryByOwnerAndSubject, so the slot check and the
		// vanity url agree on which repository wins if an owner ever ends up with
		// several active ones for a subject.
		OrderBy("updated_unix DESC, id DESC").
		Get(&repo)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, nil
	}
	return &repo, nil
}

// GetRepositoriesBySubjectIDAndOwners returns repositories for the given subject ID and owner names.
// This is an optimized batch query that fetches multiple repositories in a single database call.
// The returned slice may have fewer elements than ownerNames if some owners don't have repos for this subject.
func GetRepositoriesBySubjectIDAndOwners(ctx context.Context, subjectID int64, ownerNames []string) (RepositoryList, error) {
	if len(ownerNames) == 0 {
		return nil, nil
	}

	// Normalize owner names to lowercase for case-insensitive matching
	lowerOwnerNames := make([]string, len(ownerNames))
	for i, name := range ownerNames {
		lowerOwnerNames[i] = strings.ToLower(name)
	}

	var repos []*Repository
	err := db.GetEngine(ctx).Table("repository").Select("repository.*").
		Join("INNER", "`user`", "`user`.id = repository.owner_id").
		Where("repository.subject_id = ?", subjectID).
		In("`user`.lower_name", lowerOwnerNames).
		NoAutoCondition().
		Find(&repos)
	if err != nil {
		return nil, err
	}

	return repos, nil
}

// GetRepositoryByURL returns the repository by given url
func GetRepositoryByURL(ctx context.Context, repoURL string) (*Repository, error) {
	ret, err := giturl.ParseRepositoryURL(ctx, repoURL)
	if err != nil || ret.OwnerName == "" {
		return nil, errors.New("unknown or malformed repository URL")
	}
	return GetRepositoryByOwnerAndName(ctx, ret.OwnerName, ret.RepoName)
}

// GetRepositoryByURLRelax also accepts an SSH clone URL without user part
func GetRepositoryByURLRelax(ctx context.Context, repoURL string) (*Repository, error) {
	if !strings.Contains(repoURL, "://") && !strings.Contains(repoURL, "@") {
		// convert "example.com:owner/repo" to "@example.com:owner/repo"
		p1, p2, p3 := strings.Index(repoURL, "."), strings.Index(repoURL, ":"), strings.Index(repoURL, "/")
		if 0 < p1 && p1 < p2 && p2 < p3 {
			repoURL = "@" + repoURL
		}
	}
	return GetRepositoryByURL(ctx, repoURL)
}

// GetRepositoryByID returns the repository by given id if exists.
func GetRepositoryByID(ctx context.Context, id int64) (*Repository, error) {
	repo := new(Repository)
	has, err := db.GetEngine(ctx).ID(id).Get(repo)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, ErrRepoNotExist{ID: id, UID: 0, OwnerName: "", Name: ""}
	}
	return repo, nil
}

// GetRepositoriesMapByIDs returns the repositories by given id slice.
func GetRepositoriesMapByIDs(ctx context.Context, ids []int64) (map[int64]*Repository, error) {
	repos := make(map[int64]*Repository, len(ids))
	if len(ids) == 0 {
		return repos, nil
	}
	return repos, db.GetEngine(ctx).In("id", ids).Find(&repos)
}

// IsRepositoryModelOrDirExist returns true if the repository with given name under user has already existed.
func IsRepositoryModelOrDirExist(ctx context.Context, u *user_model.User, repoName string) (bool, error) {
	has, err := IsRepositoryModelExist(ctx, u, repoName)
	if err != nil {
		return false, err
	}
	isDir, err := util.IsDir(RepoPath(u.Name, repoName))
	return has || isDir, err
}

func IsRepositoryModelExist(ctx context.Context, u *user_model.User, repoName string) (bool, error) {
	return db.GetEngine(ctx).Get(&Repository{
		OwnerID:   u.ID,
		LowerName: strings.ToLower(repoName),
	})
}

// IsRepositorySubjectGloballyUnique checks if a repository subject is unique across all users (case-insensitive)
func IsRepositorySubjectGloballyUnique(ctx context.Context, subject string) (bool, error) {
	if subject == "" {
		return false, nil // Empty subjects are not allowed
	}

	subject = strings.ToLower(strings.TrimSpace(subject))
	// Check if subject exists in the subject table
	count, err := db.GetEngine(ctx).Where("LOWER(name) = ?", subject).Count(&Subject{})
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// GetTemplateRepo populates repo.TemplateRepo for a generated repository and
// returns an error on failure (NOTE: no error is returned for
// non-generated repositories, and TemplateRepo will be left untouched)
func GetTemplateRepo(ctx context.Context, repo *Repository) (*Repository, error) {
	if !repo.IsGenerated() {
		return nil, nil
	}

	return GetRepositoryByID(ctx, repo.TemplateID)
}

// TemplateRepo returns the repository, which is template of this repository
func (repo *Repository) TemplateRepo(ctx context.Context) *Repository {
	repo, err := GetTemplateRepo(ctx, repo)
	if err != nil {
		log.Error("TemplateRepo: %v", err)
		return nil
	}
	return repo
}

// ErrUserOwnRepos represents a "UserOwnRepos" kind of error.
type ErrUserOwnRepos struct {
	UID int64
}

// IsErrUserOwnRepos checks if an error is a ErrUserOwnRepos.
func IsErrUserOwnRepos(err error) bool {
	_, ok := err.(ErrUserOwnRepos)
	return ok
}

func (err ErrUserOwnRepos) Error() string {
	return fmt.Sprintf("user still has ownership of repositories [uid: %d]", err.UID)
}

type CountRepositoryOptions struct {
	OwnerID int64
	Private optional.Option[bool]
	// Tombstoned counts only tombstoned repositories when true and only live ones
	// when false. Unset counts both.
	Tombstoned optional.Option[bool]
}

// CountRepositories returns number of repositories.
// Argument private only takes effect when it is false,
// set it true to count all repositories.
func CountRepositories(ctx context.Context, opts CountRepositoryOptions) (int64, error) {
	sess := db.GetEngine(ctx).Where("id > 0")

	if opts.OwnerID > 0 {
		sess.And("owner_id = ?", opts.OwnerID)
	}
	if opts.Private.Has() {
		sess.And("is_private=?", opts.Private.Value())
	}
	if opts.Tombstoned.Has() {
		sess.And("is_tombstoned=?", opts.Tombstoned.Value())
	}

	count, err := sess.Count(new(Repository))
	if err != nil {
		return 0, fmt.Errorf("countRepositories: %w", err)
	}
	return count, nil
}

// UpdateRepoIssueNumbers updates one of a repositories amount of (open|closed) (issues|PRs) with the current count
func UpdateRepoIssueNumbers(ctx context.Context, repoID int64, isPull, isClosed bool) error {
	field := "num_"
	if isClosed {
		field += "closed_"
	}
	if isPull {
		field += "pulls"
	} else {
		field += "issues"
	}

	subQuery := builder.Select("count(*)").
		From("issue").Where(builder.Eq{
		"repo_id": repoID,
		"is_pull": isPull,
	}.And(builder.If(isClosed, builder.Eq{"is_closed": isClosed})))

	// builder.Update(cond) will generate SQL like UPDATE ... SET cond
	query := builder.Update(builder.Eq{field: subQuery}).
		From("repository").
		Where(builder.Eq{"id": repoID})
	_, err := db.Exec(ctx, query)
	return err
}

// CountNullArchivedRepository counts the number of repositories with is_archived is null
func CountNullArchivedRepository(ctx context.Context) (int64, error) {
	return db.GetEngine(ctx).Where(builder.IsNull{"is_archived"}).Count(new(Repository))
}

// FixNullArchivedRepository sets is_archived to false where it is null
func FixNullArchivedRepository(ctx context.Context) (int64, error) {
	return db.GetEngine(ctx).Where(builder.IsNull{"is_archived"}).Cols("is_archived").NoAutoTime().Update(&Repository{
		IsArchived: false,
	})
}

// UpdateRepositoryOwnerName updates the owner name of all repositories owned by the user
func UpdateRepositoryOwnerName(ctx context.Context, oldUserName, newUserName string) error {
	if _, err := db.GetEngine(ctx).Exec("UPDATE `repository` SET owner_name=? WHERE owner_name=?", newUserName, oldUserName); err != nil {
		return fmt.Errorf("change repo owner name: %w", err)
	}
	return nil
}

// GenerateRepoNameFromSubject generates a URL-safe repository name from a subject
// It uses the same slug generation logic as GenerateSlugFromName to ensure consistency
// between repository names and subject slugs.
func GenerateRepoNameFromSubject(subject string) string {
	if subject == "" {
		return ""
	}

	// Use the same slug generation as subjects for consistency
	// This ensures that repo names and subject slugs are always identical
	return GenerateSlugFromName(subject)
}

// IsGeneratedRepoName reports whether repoName is the name generated for the subject, either by
// GenerateRepoNameFromSubject or by the create form's script (generateRepoNameFromSubject in
// web_src/js/features/repo-common.ts). The script does not compute the hash GenerateSlugFromName
// puts in the slug of a subject without any ASCII letter or digit, or with a non-Latin letter:
// it fills in what the server used to generate ("subject" for "東京", "1980" for "Москва 1980"),
// and the server generates the real name.
func IsGeneratedRepoName(repoName, subject string) bool {
	if subject == "" {
		return false
	}
	if repoName == GenerateRepoNameFromSubject(subject) {
		return true
	}
	legacy := asciiSlug(subject)
	if legacy == "" {
		return repoName == slugFallback
	}
	return hasNonLatinLetter(subject) && repoName == legacy
}
