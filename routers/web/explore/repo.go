// Copyright 2021 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package explore

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"code.gitea.io/gitea/models/db"
	git_model "code.gitea.io/gitea/models/git"
	access_model "code.gitea.io/gitea/models/perm/access"
	"code.gitea.io/gitea/models/renderhelper"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unit"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/cache"
	"code.gitea.io/gitea/modules/charset"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/markup"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/sitemap"
	"code.gitea.io/gitea/modules/subjecttitle"
	"code.gitea.io/gitea/modules/templates"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
	"code.gitea.io/gitea/services/context"
	"code.gitea.io/gitea/services/forms"
	moderation_service "code.gitea.io/gitea/services/moderation"
	repo_service "code.gitea.io/gitea/services/repository"
	"code.gitea.io/gitea/services/sharemeta"
)

const (
	// tplExploreSubjects explore subjects page template
	tplExploreSubjects templates.TplName = "explore/subjects"
)

// RepoSearchOptions when calling search repositories
type RepoSearchOptions struct {
	OwnerID    int64
	Private    bool
	Restricted bool
	PageSize   int
	TplName    templates.TplName
	// IncludeTombstoned surfaces tombstones, which every public listing hides. Only the
	// admin panel sets it: an administrator has to be able to find a tombstone to act on it.
	IncludeTombstoned bool
	// IncludeModerationCasesRepo surfaces the moderation cases repository, which every other
	// listing hides. Only the admin panel sets it.
	IncludeModerationCasesRepo bool
}

// RenderRepoSearch render repositories search page
// This function is also used to render the Admin Repository Management page.
func RenderRepoSearch(ctx *context.Context, opts *RepoSearchOptions) {
	page := ctx.FormInt("page")
	if page <= 0 {
		page = 1
	}

	var (
		repos   []*repo_model.Repository
		count   int64
		err     error
		orderBy db.SearchOrderBy
	)

	// The listing always needs an ORDER BY, so an absent or unrecognised "sort" falls back
	// to the configured default. What the user asked for is a separate question:
	// "SortType" drives the active entry of the sort dropdown, so it stays empty unless the
	// request names a sort the page understands, and nothing looks selected before the user
	// has selected it (#292).
	requestedSort := ctx.FormString("sort")
	if order, ok := repo_model.OrderByFlatMap[requestedSort]; ok {
		orderBy = order
	} else {
		requestedSort = ""
		if order, ok := repo_model.OrderByFlatMap[setting.UI.ExploreDefaultSort]; ok {
			orderBy = order
		} else {
			orderBy = db.SearchOrderByRecentUpdated
		}
	}
	ctx.Data["SortType"] = requestedSort

	keyword := ctx.FormTrim("q")

	topicOnly := ctx.FormBool("topic")
	ctx.Data["TopicOnly"] = topicOnly

	language := ctx.FormTrim("language")
	ctx.Data["Language"] = language

	archived := ctx.FormOptionalBool("archived")
	ctx.Data["IsArchived"] = archived

	fork := ctx.FormOptionalBool("fork")
	ctx.Data["IsFork"] = fork

	mirror := ctx.FormOptionalBool("mirror")
	ctx.Data["IsMirror"] = mirror

	template := ctx.FormOptionalBool("template")
	ctx.Data["IsTemplate"] = template

	private := ctx.FormOptionalBool("private")
	ctx.Data["IsPrivate"] = private

	repos, count, err = repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
		ListOptions: db.ListOptions{
			Page:     page,
			PageSize: opts.PageSize,
		},
		Actor:              ctx.Doer,
		OrderBy:            orderBy,
		Private:            opts.Private,
		Keyword:            keyword,
		OwnerID:            opts.OwnerID,
		AllPublic:          true,
		AllLimited:         true,
		TopicOnly:          topicOnly,
		Language:           language,
		IncludeDescription: setting.UI.SearchRepoDescription,
		Archived:           archived,
		Fork:               fork,
		Mirror:             mirror,
		Template:           template,
		IsPrivate:          private,
		IncludeTombstoned:  opts.IncludeTombstoned,

		IncludeModerationCasesRepo: opts.IncludeModerationCasesRepo,
	})
	if err != nil {
		ctx.ServerError("SearchRepository", err)
		return
	}
	ctx.Data["Keyword"] = keyword
	ctx.Data["Total"] = count
	ctx.Data["Repos"] = repos
	ctx.Data["IsRepoIndexerEnabled"] = setting.Indexer.RepoIndexerEnabled

	pager := context.NewPagination(int(count), opts.PageSize, page, 5)
	pager.AddParamFromRequest(ctx.Req)
	ctx.Data["Page"] = pager

	ctx.HTML(http.StatusOK, opts.TplName)
}

// renderSubjectsSitemap writes one sitemap page for the /explore/subjects/sitemap-{idx}.xml paths.
//
// The entries are *article* URLs, not subject URLs: these sitemaps used to live under
// /explore/articles/sitemap-{idx}.xml and were served by the (now removed) article listing, so
// emitting one URL per repository here keeps crawlers seeing exactly the same set of pages —
// only the path of the sitemap itself changed. The page count advertised by the sitemap index in
// routers/web/home.go is derived from the repository count for the same reason.
func renderSubjectsSitemap(ctx *context.Context) {
	page := int(ctx.PathParamInt64("idx"))
	if page <= 0 {
		page = 1
	}

	// Sitemaps are for crawlers, so they are uniformly public-only: no per-user scoping, which
	// would leak private article URLs into cache-friendly .xml responses and desync the page
	// count advertised by the sitemap index in routers/web/home.go, which only counts public
	// repositories of public owners.
	repos, _, err := repo_model.SearchRepository(ctx, repo_model.SearchRepoOptions{
		ListOptions: db.ListOptions{
			Page:     page,
			PageSize: setting.UI.SitemapPagingNum,
		},
		Actor: ctx.Doer,
		// The id tiebreak keeps pagination stable when update times collide: without it the
		// databases split ties differently, so a repository could move between sitemap pages
		// (or, with every fixture at updated_unix 0, land on an arbitrary page in tests).
		OrderBy:   db.SearchOrderByRecentUpdated + ", id ASC",
		AllPublic: true,
	})
	if err != nil {
		ctx.ServerError("SearchRepository", err)
		return
	}

	m := sitemap.NewSitemap()
	for _, item := range repos {
		m.Add(sitemap.URL{URL: item.HTMLURL(ctx), LastMod: item.UpdatedUnix.AsTimePtr()})
	}
	ctx.Resp.Header().Set("Content-Type", "text/xml")
	if _, err := m.WriteTo(ctx.Resp); err != nil {
		log.Error("Failed writing sitemap: %v", err)
	}
}

// Subjects render explore subjects page (articles list)
func Subjects(ctx *context.Context) {
	// The sitemap paths (/explore/subjects/sitemap-{idx}.xml) are served by this handler too.
	if ctx.PathParam("idx") != "" {
		renderSubjectsSitemap(ctx)
		return
	}

	ctx.Data["UsersPageIsDisabled"] = setting.Service.Explore.DisableUsersPage
	ctx.Data["OrganizationsPageIsDisabled"] = setting.Service.Explore.DisableOrganizationsPage
	ctx.Data["CodePageIsDisabled"] = setting.Service.Explore.DisableCodePage
	ctx.Data["Title"] = ctx.Tr("explore")
	ctx.Data["PageIsExplore"] = true
	ctx.Data["PageIsExploreSubjects"] = true

	// Get page number
	page := ctx.FormInt("page")
	if page <= 0 {
		page = 1
	}

	// Get sort order. The listing always needs an ORDER BY, so an absent or unrecognised
	// "sort" falls back to the default; "SortType" only carries a sort the request actually
	// named, so the sort dropdown shows nothing as selected until the user selects
	// something (#292).
	requestedSort := ctx.FormString("sort")
	orderBy := repo_model.SubjectOrderBy(repo_model.SubjectSortType(requestedSort))
	if orderBy == "" {
		requestedSort = ""
		orderBy = repo_model.SubjectOrderBy(repo_model.SubjectSortRecentUpdate)
	}
	ctx.Data["SortType"] = requestedSort

	// Get search keyword
	keyword := ctx.FormTrim("q")
	ctx.Data["Keyword"] = keyword

	// Get filter options: whether the subject's root repository is archived, and whether it has forks
	archived := ctx.FormOptionalBool("archived")
	ctx.Data["IsArchived"] = archived

	hasForks := ctx.FormOptionalBool("fork")
	ctx.Data["HasForks"] = hasForks

	var exactMatch *repo_model.Subject
	var similarSubjects []*repo_model.Subject
	var allSubjects []*repo_model.Subject
	var count int64

	// If there's a search keyword, separate exact matches from similar matches
	if keyword != "" {
		// First, find exact match
		exactSubjects, exactCount, err := repo_model.FindSubjects(ctx, repo_model.FindSubjectsOptions{
			ListOptions: db.ListOptions{
				Page:     1,
				PageSize: 1,
			},
			Keyword:        keyword,
			OrderBy:        orderBy,
			ExactMatchOnly: true,
			Archived:       archived,
			HasForks:       hasForks,
		})
		if err != nil {
			ctx.ServerError("FindSubjects (exact)", err)
			return
		}

		// If we found an exact match, prepare for batch loading
		excludeIDs := make([]int64, 0)
		if exactCount > 0 && len(exactSubjects) > 0 {
			excludeIDs = append(excludeIDs, exactSubjects[0].ID)
		}

		// Find similar subjects (excluding the exact match)
		similarResults, err := repo_model.FindSimilarSubjects(ctx, repo_model.FindSimilarSubjectsOptions{
			Keyword:    keyword,
			Limit:      20,
			ExcludeIDs: excludeIDs,
			OrderBy:    orderBy,
			Archived:   archived,
			HasForks:   hasForks,
		})
		if err != nil {
			ctx.ServerError("FindSimilarSubjects", err)
			return
		}

		if len(exactSubjects) > 0 {
			exactMatch = exactSubjects[0]
		}
		similarSubjects = similarResults

		// The filtered lookup above decides whether the exact-match row is rendered, but it must
		// not decide whether the "want to create it?" offer is made.
		if exactMatch == nil && !loadExactSubject(ctx, keyword) {
			return
		}
		// The "create new subject" offer prefills a title that follows the subject title rule
		// ("C# basics" → "C basics", "iPhone" → "IPhone"); it is hidden when nothing valid is left.
		ctx.Data["NewSubjectTitle"] = subjecttitle.Clean(keyword)

		// For pagination total, we count exact + similar
		count = int64(len(similarSubjects))
		if exactMatch != nil {
			count++
		}
	} else {
		// No search keyword - show all subjects with pagination
		subjects, totalCount, err := repo_model.FindSubjects(ctx, repo_model.FindSubjectsOptions{
			ListOptions: db.ListOptions{
				Page:     page,
				PageSize: setting.UI.ExplorePagingNum,
			},
			Keyword:  keyword,
			OrderBy:  orderBy,
			Archived: archived,
			HasForks: hasForks,
		})
		if err != nil {
			ctx.ServerError("FindSubjects", err)
			return
		}

		allSubjects = subjects
		count = totalCount
	}

	// The rows show the summary of each subject's original article and its latest update
	// (#248), loaded for all the listed subjects at once.
	listed := slices.Concat(allSubjects, similarSubjects)
	if exactMatch != nil {
		listed = append(listed, exactMatch)
	}
	if err := repo_model.LoadSubjectListings(ctx, listed, ctx.Doer); err != nil {
		ctx.ServerError("LoadSubjectListings", err)
		return
	}

	ctx.Data["Total"] = count
	ctx.Data["Subjects"] = allSubjects
	ctx.Data["ExactMatch"] = exactMatch
	ctx.Data["SimilarSubjects"] = similarSubjects
	ctx.Data["HasSearchKeyword"] = keyword != ""

	pager := context.NewPagination(int(count), setting.UI.ExplorePagingNum, page, 5)
	pager.AddParamFromRequest(ctx.Req)
	ctx.Data["Page"] = pager

	ctx.HTML(http.StatusOK, tplExploreSubjects)
}

// loadExactSubject exposes the subject that the search keyword would resolve to as
// ctx.Data["ExactSubject"], looked up without any of the active filters.
//
// The subjects list offers to create a subject when its own, filtered query comes back without
// an exact match, and taking that offer routes through GetOrCreateSubject, which returns the
// existing subject and just attaches the new article to it. So a subject that merely happens to
// be hidden - by "not a fork", by "archived" - invites the user to create a duplicate (#319).
// shared/subject/list.tmpl uses this key to link to the subject instead.
//
// The lookup goes through the slug on purpose: it is UNIQUE and is exactly the collision rule
// GetOrCreateSubject applies, so any keyword that would be swallowed by an existing subject is
// caught here, including one that only differs by accents, punctuation or case. A keyword
// without any ASCII letter or digit (three apostrophes) only matches the subject with that very title
// (GenerateSlugFromName gives it a slug of its own, #401).
//
// The key is only set when /subject/{name} can actually render the subject, i.e. when it has at
// least one public repository - the same lookup RepoAssignmentBySubject performs - so the link
// the template offers cannot dead-end in a 404. A subject with nothing public behind it keeps
// the create offer, which attaches the new article to that very subject rather than duplicating
// it. Returns false when it has already sent a server error.
func loadExactSubject(ctx *context.Context, keyword string) bool {
	subject, err := repo_model.GetSubjectBySlug(ctx, repo_model.GenerateSlugFromName(keyword))
	if err != nil {
		if !repo_model.IsErrSubjectNotExist(err) {
			ctx.ServerError("GetSubjectBySlug", err)
			return false
		}
		return true
	}

	if _, err := repo_model.GetPublicRepositoryBySubject(ctx, subject.Name); err != nil {
		if !repo_model.IsErrRepoWithSubjectNotExist(err) && !repo_model.IsErrSubjectNotExist(err) {
			ctx.ServerError("GetPublicRepositoryBySubject", err)
			return false
		}
		return true
	}

	ctx.Data["ExactSubject"] = subject
	return true
}

// RepoHistory renders repository history page - an alternative interface to repo home
func RepoHistory(ctx *context.Context) {
	// Set page metadata
	ctx.Data["Title"] = ctx.Repo.Repository.FullName() + " - History View"
	ctx.Data["PageIsRepoHistory"] = true
	ctx.Data["IsRepoHistoryView"] = true

	// Determine which sub-view to render (bubble | table | article)
	view := ctx.FormString("view")
	if view == "" {
		// Default to bubble view per UX requirement
		view = "bubble"
	}
	ctx.Data["HistoryView"] = view
	ctx.Data["IsBubbleView"] = view == "bubble"
	ctx.Data["IsTableView"] = view == "table"
	ctx.Data["IsArticleView"] = view == "article"

	switch {
	case view == "article" && ctx.PathParam("reponame") != "":
		// /explore/articles/history/{username}/{reponame} names its article in the path
		// (RepoAssignment), like an article url: that article is the one rendered
		ctx.Data["ArticleChosen"] = true
		ctx.Data["SubjectSelected"] = SubjectSelectedValue(ctx.Repo.Repository)
	case view == "article":
		ctx.Data["ArticleChosen"] = chooseSubjectArticle(ctx)
		if ctx.Written() {
			return
		}
	default:
		if repo := selectedSubjectArticle(ctx); repo != nil {
			// the Bubble and Table views render nothing for the selection, but their
			// links (the Table view's Sort menu) carry it
			ctx.Data["SubjectSelected"] = SubjectSelectedValue(repo)
		}
	}

	// Call the main repository home logic
	// This duplicates the functionality of repo.Home but in the explore context
	RenderRepositoryHistory(ctx)
}

// chooseSubjectArticle decides which article the Article view of the subject page
// renders, and reports whether one is chosen at all:
//   - the article named by the "selected={owner}/{repo}" parameter (the view tabs of the
//     compare page and of an article carry it), rendered directly instead of the subject's
//     main article being rendered and then swapped on the client (#405). It is only
//     accepted when it is one of the live articles of this subject's fork graph, which is
//     the set the Bubble and Table views offer; anything else is ignored and the rules
//     below decide;
//   - otherwise the subject's only article, when it has a single one;
//   - otherwise none: the view asks the reader to select an article, and the main
//     article is not rendered for nothing.
func chooseSubjectArticle(ctx *context.Context) bool {
	graph := subjectForkGraph(ctx)
	if graph == nil {
		return true // no graph to choose from: keep the main article, as before
	}

	if repo := selectedSubjectArticle(ctx); repo != nil {
		if repo.ID == ctx.Repo.Repository.ID {
			ctx.Data["SubjectSelected"] = SubjectSelectedValue(repo)
			return true
		}
		// A selection that cannot be set up (a broken repository, no default branch, no
		// access) is ignored like any other bad one, instead of failing the whole page.
		if err := repo.LoadSubject(ctx); err != nil {
			log.Warn("LoadSubject for %s: %v", repo.FullName(), err)
		} else if !context.SubjectArticleReadable(ctx, repo) {
			log.Warn("The selected article %s cannot be rendered; ignoring the selection", repo.FullName())
		} else {
			context.AssignSubjectRepository(ctx, repo)
			if ctx.Written() {
				return false
			}
			context.RepoRefByDefaultBranch()(ctx)
			ctx.Data["SubjectSelected"] = SubjectSelectedValue(repo)
			return true
		}
	}

	return liveArticleCount(graph.Articles()) == 1
}

// SubjectSelectedValue is repo as the "selected={owner}/{repo}" parameter names it.
func SubjectSelectedValue(repo *repo_model.Repository) string {
	return repo.OwnerName + "/" + repo.Name
}

// liveArticleCount is the number of articles that are not tombstones: the graph keeps a
// deleted article for the ancestry of its forks, but it cannot be read.
func liveArticleCount(articles []*repo_service.ForkGraphEntry) int {
	live := 0
	for _, entry := range articles {
		if !entry.Repo.IsTombstone() {
			live++
		}
	}
	return live
}

// selectedSubjectArticle is the live article of the subject's fork graph that the
// "selected={owner}/{repo}" parameter names, or nil.
func selectedSubjectArticle(ctx *context.Context) *repo_model.Repository {
	selected := ctx.FormString("selected")
	if selected == "" {
		return nil
	}
	graph := subjectForkGraph(ctx)
	if graph == nil {
		return nil
	}
	for _, entry := range graph.Articles() {
		repo := entry.Repo
		if strings.EqualFold(selected, SubjectSelectedValue(repo)) && !repo.IsTombstone() {
			return repo
		}
	}
	return nil
}

// subjectForkGraphDataKey holds the subject's fork graph for the rest of the request.
const subjectForkGraphDataKey = "SubjectForkGraph"

// subjectForkGraph builds the subject's fork graph, once per request: the Table view is
// built from it, it decides which article the Article view renders, its contributor
// counts are reused by the article view, and it is embedded in the page for the Bubble
// view, which used to request the very same graph from the API right after the page
// loaded. Returns nil when the graph cannot be built.
func subjectForkGraph(ctx *context.Context) *repo_service.ForkGraphResponse {
	if graph, ok := ctx.Data[subjectForkGraphDataKey].(*repo_service.ForkGraphResponse); ok {
		return graph
	}
	graph, err := repo_service.BuildForkGraph(ctx, ctx.Repo.Repository, repo_service.SubjectForkGraphParams(), ctx.Doer)
	if err != nil {
		log.Warn("BuildForkGraph for %s: %v", ctx.Repo.Repository.FullName(), err)
		// the Table view then says the articles could not be listed, not that there are none
		ctx.Data["SubjectForkGraphFailed"] = true
	}
	ctx.Data[subjectForkGraphDataKey] = graph
	return graph
}

// RenderRepositoryHistory duplicates repo.Home functionality for the history view
// This is exported so it can be called from the article route handler
func RenderRepositoryHistory(ctx *context.Context) {
	// Handle feed requests
	if handleRepoHistoryFeed(ctx) {
		return
	}

	// The Bubble view's API fallback requests the very graph the page embeds
	// (custom/templates/shared/repo/bubble.tmpl). A template.URL, or the template would
	// escape its "&" and "=" as query data.
	ctx.Data["SubjectForkGraphQuery"] = template.URL(repo_service.SubjectForkGraphQuery()) //nolint:gosec // built by url.Values.Encode from constants

	// Check repository viewability
	if !ctx.Repo.Repository.UnitEnabled(ctx, unit.TypeCode) {
		ctx.NotFound(errors.New("code unit disabled for repository"))
		return
	}

	// Where a signed-out reader is sent to sign in or up from the article (the banner of
	// the Edit tab, its Fork and Submit changes buttons, the Watch button): back to this
	// very page, query included, so that the view, the tab and the selection are kept.
	if ctx.Doer == nil {
		setArticleSignInLinks(ctx)
	}
	// The "…" menu's Report opens the report form (#539) only while moderation is on; it is
	// otherwise shown, unavailable. (Set before the returns below, for every frame the
	// article section renders in.)
	ctx.Data["ModerationEnabled"] = setting.Moderation.Enabled

	// Set up basic repository data
	title := ctx.Locale.TrString("repo.history_page_title", ctx.Repo.Repository.Owner.Name+"/"+ctx.Repo.Repository.Name)
	if ctx.Repo.Repository.Description != "" {
		title += ": " + ctx.Repo.Repository.Description
	}
	ctx.Data["Title"] = title
	ctx.Data["PageIsViewCode"] = true
	ctx.Data["RepositoryUploadEnabled"] = false // Disable uploads in history view
	// The article header's count (shared/repo/article) compares it with 0 to tell an
	// unknown count (-1) from a real one, which fails on a missing value: an empty
	// article (a brand-new subject's first one) or a tombstone renders the header without
	// reaching the count below, so it starts as the empty article's real count, 0.
	ctx.Data["ReadmeContributorCount"] = int64(0)

	// The subject's articles, for every page of it (a tombstone's and an empty
	// article's too, which return early below): neither needs the git repository.
	sortBy := historyTableSort(ctx.FormString("sort"))
	ctx.Data["HistoryTableSort"] = sortBy
	ctx.Data["HistoryForkEntries"] = buildHistoryTableEntries(ctx, sortBy)
	// The Bubble view draws this same graph instead of requesting it from the API
	// again. A page opened on the Article view (an article url, the editor, a version)
	// does not embed it: the Bubble view is not on screen there, and if the reader
	// switches to it, it asks the API once.
	if graph := subjectForkGraph(ctx); graph != nil && ctx.Data["IsArticleView"] != true {
		ctx.PageData["subjectForkGraph"] = graph
	}
	setCompareForkLink(ctx)

	// A tombstone keeps its git data on disk only so that its forks retain a valid
	// ancestor. The git repository is deliberately left unopened, so no file, README or
	// commit metadata is loaded: the frame is rendered and the article section shows the
	// deletion notice instead.
	if ctx.Repo.Repository.IsTombstone() {
		ctx.Data["BranchName"] = ctx.Repo.Repository.DefaultBranch
		ctx.Data["RepoLink"] = ctx.Repo.Repository.LinkCtx(ctx)
		ctx.Data["ArticleMode"] = "read"
		ctx.Data["IsArticleModeRead"] = true
		ctx.Data["ReadmeRequested"] = true
		ctx.HTML(http.StatusOK, "explore/repo_history")
		return
	}

	// For empty/broken repositories, render the history view which will show a "Create first article" bubble
	if ctx.Repo.Repository.IsEmpty || ctx.Repo.Repository.IsBroken() {
		ctx.Data["IsRepoEmpty"] = true
		ctx.Data["BranchName"] = ctx.Repo.Repository.DefaultBranch
		ctx.Data["RepoLink"] = ctx.Repo.Repository.LinkCtx(ctx)
		if ctx.Doer != nil {
			ctx.Data["CloneButtonOriginLink"] = ctx.Repo.Repository.CloneLink(ctx, ctx.Doer)
		}
		ctx.HTML(http.StatusOK, "explore/repo_history")
		return
	}

	// The request's own handle of the repository (shared with the rest of the request,
	// closed when it ends), not one more of its own
	gitRepo, closer, err := gitrepo.RepositoryFromContextOrOpen(ctx, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("OpenRepository", err)
		return
	}
	defer closer.Close()

	// Get default branch
	defaultBranch := ctx.Repo.Repository.DefaultBranch

	// Check if a commit is already set (e.g., from ArticleCommitView for versioned views)
	// If so, use that commit instead of fetching from the default branch
	var commit *git.Commit
	if ctx.Repo.Commit != nil {
		// Use the pre-set commit (for versioned article views)
		commit = ctx.Repo.Commit
	} else {
		// Get commit for default branch
		commit, err = gitRepo.GetBranchCommit(defaultBranch)
		if err != nil {
			ctx.ServerError("GetBranchCommit", err)
			return
		}
		ctx.Repo.Commit = commit
		ctx.Repo.CommitID = commit.ID.String()
		ctx.Repo.BranchName = defaultBranch
	}

	// Set up repository context
	ctx.Repo.GitRepo = gitRepo
	ctx.Repo.TreePath = ""

	// Get repository tree entries
	entries, err := commit.ListEntries()
	if err != nil {
		ctx.ServerError("Commit.ListEntries", err)
		return
	}

	// Set up template data
	ctx.Data["BranchName"] = defaultBranch
	ctx.Data["CommitID"] = commit.ID.String()
	ctx.Data["TreePath"] = ""
	ctx.Data["Files"] = entries
	ctx.Data["LastCommit"] = commit
	ctx.Data["LastCommitUser"] = commit.Committer

	// Repository metadata
	ctx.Data["RepoLink"] = ctx.Repo.Repository.LinkCtx(ctx)
	ctx.Data["CloneButtonOriginLink"] = ctx.Repo.Repository.CloneLink(ctx, ctx.Doer)

	// For Article view, handle mode parameter and load README content. A subject page whose
	// Article view has no article chosen (see chooseSubjectArticle) renders none.
	if ctx.Data["IsArticleView"] == true && ctx.Data["ArticleChosen"] == true {
		// Determine the reference path for rendering (branch or commit)
		var refPath string
		if ctx.Repo.BranchName != "" {
			refPath = path.Join("branch", util.PathEscapeSegments(ctx.Repo.BranchName))
		} else if ctx.Repo.CommitID != "" {
			refPath = path.Join("commit", ctx.Repo.CommitID)
		} else {
			refPath = path.Join("branch", util.PathEscapeSegments(defaultBranch))
		}
		prepareArticleView(ctx, gitRepo, entries, refPath)
		if ctx.Written() {
			return
		}
	}

	// Render the history view template
	ctx.HTML(http.StatusOK, "explore/repo_history")
}

// articleContributorCount returns the contributor count of the article in the context,
// taken from the request's fork graph when the article is one of its nodes, or -1 when
// it cannot be computed (shown as unknown, like the bubble and the table row).
func articleContributorCount(ctx *context.Context, gitRepo *git.Repository) int64 {
	repo := ctx.Repo.Repository
	if graph := subjectForkGraph(ctx); graph != nil {
		for _, entry := range graph.Articles() {
			if entry.Repo.ID == repo.ID && entry.ContributorCount >= 0 {
				return entry.ContributorCount
			}
		}
	}
	return repo_service.ArticleContributorCountOrUnknown(gitRepo, repo)
}

// historyTableEntry is one row of the subject's Table view.
type historyTableEntry struct {
	Repo *repo_model.Repository
	// ContributorCount is -1 when the count is unknown.
	ContributorCount int64
	Updated          timeutil.TimeStamp
	Description      string
}

// buildHistoryTableEntries lists the articles of the subject for the Table view. The
// rows are the nodes of the very fork graph the Bubble view draws, built with the same
// parameters, so the table has exactly one row per bubble, forks of forks included,
// and each row carries the bubble's contributor count (#405). It used to list the
// direct forks of the requested repository only, with counts computed differently.
// sortBy is the Sort menu's order, from historyTableSort.
func buildHistoryTableEntries(ctx *context.Context, sortBy string) []*historyTableEntry {
	graph := subjectForkGraph(ctx)
	if graph == nil {
		return nil
	}
	graphEntries := graph.Articles()
	entries := make([]*historyTableEntry, 0, len(graphEntries))
	for _, e := range graphEntries {
		// (their subjects are loaded with the graph: batchLoadRepositoryAttributes)
		entries = append(entries, &historyTableEntry{
			Repo:             e.Repo,
			ContributorCount: e.ContributorCount,
			Updated:          e.Repo.UpdatedUnix,
			Description:      e.Repo.Description,
		})
	}
	sortHistoryTableEntries(entries, sortBy)
	return entries
}

// historyTableSort is the Table view's sort order, one of its Sort menu's
// (custom/templates/shared/repo/table.tmpl): "most_contrib" when the url names none
// or an unknown one. Figma's Table view (641:61176) opens on "Most contributors",
// checked in the menu, with the rows in that order (#436 item 1).
func historyTableSort(sortBy string) string {
	switch sortBy {
	case "most_contrib", "least_contrib", "latest":
		return sortBy
	}
	return "most_contrib"
}

// sortHistoryTableEntries orders the Table view's rows by its Sort menu
// (custom/templates/shared/repo/table.tmpl): "most_contrib" and "least_contrib" by
// contributor count, rows whose count is unknown last either way; "latest" by last
// update, newest first. sortBy is one of these, as historyTableSort returns it; rows that
// tie keep the fork graph's own order.
func sortHistoryTableEntries(entries []*historyTableEntry, sortBy string) {
	switch sortBy {
	case "most_contrib", "least_contrib":
		most := sortBy == "most_contrib"
		sort.SliceStable(entries, func(i, j int) bool {
			a, b := entries[i].ContributorCount, entries[j].ContributorCount
			if (a < 0) != (b < 0) {
				return b < 0 // a known count comes before an unknown one
			}
			if most {
				return a > b
			}
			return a < b
		})
	case "latest":
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].Updated > entries[j].Updated
		})
	}
}

// handleRepoHistoryFeed handles RSS/Atom feed requests for repository history
func handleRepoHistoryFeed(ctx *context.Context) bool {
	if !setting.Other.EnableFeed {
		return false
	}

	// Check if this is a feed request
	repoName := ctx.PathParam("reponame")
	if strings.HasSuffix(repoName, ".rss") || strings.HasSuffix(repoName, ".atom") {
		// Handle feed logic here if needed
		return true
	}
	return false
}

// setArticleSignInLinks sets the sign in and sign up links of a signed-out reader's
// article page, which return to the page requested.
func setArticleSignInLinks(ctx *context.Context) {
	currentURL, _ := ctx.Data["CurrentURL"].(string) // AppSubURL + the request's URI
	back := url.QueryEscape(currentURL)
	ctx.Data["ArticleSignInLink"] = setting.AppSubURL + "/user/login?redirect_to=" + back
	ctx.Data["ArticleSignUpLink"] = setting.AppSubURL + "/user/sign_up?redirect_to=" + back
}

// setCompareForkLink sets where the Compare banner's "No forks yet" notice leads with
// "Fork this article" (#451), on a subject with a single article, the only one that
// shows the notice: the article's Edit tab, whose Fork button forks it, or for a
// signed-out reader the sign-in page, which returns there. A signed-in reader who
// cannot fork the article (its owner or a maintainer, or one blocked by the subject
// rule) gets no link, by the very rule the Edit tab offers its Fork button by
// (NeedsFork, prepareArticleForkOnEditData), and the notice says so instead
// ("CompareCannotFork").
func setCompareForkLink(ctx *context.Context) {
	graph := subjectForkGraph(ctx)
	if graph == nil || liveArticleCount(graph.Articles()) != 1 {
		return
	}
	editLink := ctx.Repo.Repository.LinkCtx(ctx) + "?view=article&mode=edit"
	if ctx.Doer == nil {
		ctx.Data["CompareForkLink"] = setting.AppSubURL + "/user/login?redirect_to=" + url.QueryEscape(editLink)
		return
	}
	perms, err := repo_service.CheckForkOnEditPermissions(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		// only a link of a notice: the page is still rendered, the notice without it
		log.Warn("CheckForkOnEditPermissions for %s: %v", ctx.Repo.Repository.FullName(), err)
		return
	}
	if perms.NeedsFork {
		ctx.Data["CompareForkLink"] = editLink
	} else {
		ctx.Data["CompareCannotFork"] = true
	}
}

// loadArticleBaseRepo loads the repository a fork was made from, for the "Fork of:"
// line, when the reader may see it: a public fork of an article made private since
// would otherwise name that article. A failed lookup leaves the line out.
func loadArticleBaseRepo(ctx *context.Context) {
	repo := ctx.Repo.Repository
	if !repo.IsFork || repo.BaseRepo != nil {
		return
	}
	base, err := repo_model.GetRepositoryByID(ctx, repo.ForkID)
	if err != nil {
		if !repo_model.IsErrRepoNotExist(err) {
			log.Error("the base repository of %s: %v", repo.FullName(), err)
		}
		return
	}
	if base.IsPrivate {
		perm, err := access_model.GetUserRepoPermission(ctx, base, ctx.Doer)
		if err != nil {
			log.Error("GetUserRepoPermission on %s: %v", base.FullName(), err)
			return
		}
		if !perm.HasAnyUnitAccessOrPublicAccess() {
			return
		}
	}
	if err := base.LoadOwner(ctx); err != nil {
		log.Error("the owner of %s: %v", base.FullName(), err)
		return
	}
	repo.BaseRepo = base
}

// prepareArticleView prepares data for the article view (README display with read/edit/history/settings modes)
// refPath is the reference path for rendering (e.g., "branch/main" or "commit/abc123")
func prepareArticleView(ctx *context.Context, gitRepo *git.Repository, entries []*git.TreeEntry, refPath string) {
	// Determine mode (read/edit/history)
	mode := ctx.FormString("mode")
	if mode == "" {
		mode = "read"
	}
	ctx.Data["ArticleMode"] = mode
	ctx.Data["IsArticleModeRead"] = mode == "read"
	ctx.Data["IsArticleModeEdit"] = mode == "edit"
	ctx.Data["IsArticleModeHistory"] = mode == "history"
	ctx.Data["IsArticleModeSettings"] = mode == "settings"
	ctx.Data["ReadmeRequested"] = true
	// the Edit tab's Summary field (shared/repo/summary_field.tmpl, #475)
	ctx.Data["ArticleSummaryMaxLength"] = forms.MaxArticleSummaryLength

	// Article routes set "ArticleLink" to the route the article was requested through;
	// other entry points (subject page) fall back to the vanity article URL.
	if _, ok := ctx.Data["ArticleLink"]; !ok {
		ctx.Data["ArticleLink"] = ctx.Repo.Repository.LinkCtx(ctx)
	}

	// The path block names the article a fork was made from ("Fork of: …"). Only some
	// routes load the base repository (not the subject page's article selection), and it
	// is only a line of the page, so a failed lookup is logged and the line left out.
	loadArticleBaseRepo(ctx)

	// The "…" menu only offers Settings to the article owner and the delegates managing
	// its collaborators (#477), so both must be known in every mode (edit mode refines
	// ownership via prepareArticleForkOnEditData).
	isRepoOwner := ctx.Doer != nil && ctx.Repo.Repository.OwnerID == ctx.Doer.ID
	ctx.Data["IsRepoOwner"] = isRepoOwner
	canManage, ok := prepareArticleCollaboratorsData(ctx, isRepoOwner, mode)
	if !ok {
		return
	}
	// Settings has no tab to fall back on (#477): someone who may not manage the article
	// is shown the article to read instead of an empty page.
	if mode == "settings" && !canManage {
		mode = "read"
		ctx.Data["ArticleMode"] = mode
		ctx.Data["IsArticleModeRead"] = true
		ctx.Data["IsArticleModeSettings"] = false
	}

	// The settings tab swaps the Transfer section for a "Cancel transfer" one while a
	// transfer awaits the recipient's confirmation. The repo assignment middleware already
	// loaded the pending transfer with its recipient, so reuse it instead of querying again.
	if isRepoOwner {
		if transfer, ok := ctx.Data["RepoTransfer"].(*repo_model.RepoTransfer); ok {
			ctx.Data["ArticleTransferRecipient"] = transfer.Recipient
		}

		// Deleting an article that has forks only leaves a tombstone behind, so the delete
		// modal has to say so up front. Only the settings tab renders that modal, so the
		// fork lookup is skipped in the other modes.
		if mode == "settings" {
			willBeTombstoned, err := repo_service.WouldBeTombstonedOnDelete(ctx, ctx.Repo.Repository)
			if err != nil {
				// the warning is informational, a failed lookup must not take the page down
				log.Error("WouldBeTombstonedOnDelete %s: %v", ctx.Repo.Repository.FullName(), err)
			}
			ctx.Data["RepoWillBeTombstoned"] = willBeTombstoned
		}
	}

	// Find README.md file
	readmeFile := sharemeta.FindReadme(entries)
	if readmeFile == nil {
		ctx.Data["ReadmeError"] = "No README.md file found in repository"
		return
	}

	readmeTreePath := readmeFile.Name()
	ctx.Data["ReadmeTreePath"] = readmeTreePath

	// Get the blob for the README
	blob := readmeFile.Blob()
	if blob == nil {
		ctx.ServerError("Blob is nil", errors.New("readme blob is nil"))
		return
	}

	// The article's contributor count, the very number its bubble and table row show
	// (#405). The fork graph of this request already holds it, so it is only computed
	// here for an article outside the graph. For forks, only the contributors who
	// committed after the fork was created are counted.
	defaultBranch := ctx.Repo.Repository.DefaultBranch
	ctx.Data["ReadmeContributorCount"] = articleContributorCount(ctx, gitRepo)

	// Get last commit for the readme file
	changeTimes := newArticleChangeTimes(ctx, ctx.Repo.Repository)
	lastCommit, err := gitRepo.GetCommitByPath(readmeTreePath)
	if err != nil {
		log.Warn("Failed to get last commit: %v", err)
	} else {
		ctx.Data["ReadmeLastCommit"] = lastCommit
		ctx.Data["ReadmeLastUpdated"] = changeTimes.of(lastCommit)
	}

	// Handle different modes
	switch mode {
	case "read":
		// For read mode, render the README content
		buf, dataRc, err := getReadmeContent(blob)
		if err != nil {
			ctx.ServerError("getReadmeContent", err)
			return
		}
		defer dataRc.Close()

		// Check file size
		fileSize := blob.Size()
		if fileSize >= setting.UI.MaxDisplayFileSize {
			ctx.Data["IsFileTooLarge"] = true
			prepareSourceRequests(ctx, gitRepo, nil)
			return
		}

		// (read once, for whichever of the two renderings below is used; it is small)
		raw, err := io.ReadAll(charset.ToUTF8WithFallbackReader(io.MultiReader(bytes.NewReader(buf), dataRc), charset.ConvertOpts{}))
		if err != nil {
			ctx.ServerError("ReadAll", err)
			return
		}

		hasSourceRequests := prepareSourceRequests(ctx, gitRepo, raw)

		// Detect if this is markup
		if markupType := markup.DetectMarkupTypeByFileName(readmeFile.Name()); markupType != "" {
			ctx.Data["IsMarkup"] = true
			ctx.Data["MarkupType"] = markupType

			rctx := renderhelper.NewRenderContextRepoFile(ctx, ctx.Repo.Repository, renderhelper.RepoFileOptions{
				CurrentRefPath:  refPath,
				CurrentTreePath: "",
			}).
				WithMarkupType(markupType).
				WithRelativePath(readmeTreePath)
			// The article's front matter (the imports' title, source, license, attribution,
			// fetched_at) is not shown: the figma's Read tab (641:65454) goes from the
			// summary straight to the article. (A copy: the metas may be shared.)
			metas := maps.Clone(rctx.RenderOptions.Metas)
			if metas == nil {
				metas = map[string]string{}
			}
			metas["markdownRenderMetaAs"] = string(markup.RenderMetaAsNone)
			// The flagged passages are found by their block's source range. Only then: the
			// attribute is on nobody else's page.
			rctx = rctx.WithMetas(metas).WithSourceRanges(hasSourceRequests)

			var escapeStatus *charset.EscapeStatus
			escapeStatus, ctx.Data["FileContent"], err = markupRender(ctx, rctx, bytes.NewReader(raw))
			if err != nil {
				log.Error("Render failed for %s in %-v: %v", readmeFile.Name(), ctx.Repo.Repository, err)
				ctx.Data["IsMarkup"] = false
			}
			ctx.Data["EscapeStatus"] = escapeStatus
		}

		if ctx.Data["IsMarkup"] != true {
			ctx.Data["IsPlainText"] = true
			contentEscaped := template.HTMLEscapeString(util.UnsafeBytesToString(raw))
			ctx.Data["EscapeStatus"], ctx.Data["FileContent"] = charset.EscapeControlHTML(template.HTML(contentEscaped), ctx.Locale)
		}

		ctx.Data["FileSize"] = fileSize
		ctx.Data["CanEditReadmeFile"] = ctx.Repo.Repository.CanEnableEditor()
	case "edit":
		// For edit mode, load raw content
		buf, dataRc, err := getReadmeContent(blob)
		if err != nil {
			ctx.ServerError("getReadmeContent", err)
			return
		}
		defer dataRc.Close()

		fileSize := blob.Size()
		if fileSize >= setting.UI.MaxDisplayFileSize {
			ctx.Data["NotEditableReason"] = ctx.Tr("repo.editor.cannot_edit_too_large_file")
			prepareSourceRequests(ctx, gitRepo, nil)
		} else {
			allContent, err := io.ReadAll(io.MultiReader(bytes.NewReader(buf), dataRc))
			if err != nil {
				ctx.ServerError("ReadAll", err)
				return
			}
			if content, err := charset.ToUTF8(allContent, charset.ConvertOpts{KeepBOM: true}); err != nil {
				ctx.Data["FileContent"] = string(allContent)
			} else {
				ctx.Data["FileContent"] = content
			}
			prepareSourceRequests(ctx, gitRepo, allContent)
		}
		ctx.Data["FileSize"] = fileSize
		ctx.Data["IsAttachmentEnabled"] = setting.Attachment.Enabled

		// Set up fork-on-edit context data
		prepareArticleForkOnEditData(ctx)
	case "history":
		// The Sort menu (#435, figma 641:64306/641:64307) switches the table between the
		// article's changes (its commit history, the default) and its forks. Its parameter
		// is not "sort", which the Table view's own Sort menu uses on the same page.
		page := ctx.FormInt("page")
		if page <= 0 {
			page = 1
		}
		if ctx.FormString("history") == "forks" {
			ctx.Data["HistorySort"] = "forks"
			listArticleForks(ctx, page)
			return
		}
		ctx.Data["HistorySort"] = "changes"

		// the History tab lists the changes to the article's file, so its pager counts those
		commitsCount, err := readmeCommitsCount(ctx, gitRepo, defaultBranch, readmeTreePath, lastCommit)
		if err != nil {
			ctx.ServerError("FileCommitsCount", err)
			return
		}

		commits, err := gitRepo.CommitsByFileAndRange(
			git.CommitsByFileAndRangeOptions{
				Revision: defaultBranch,
				File:     readmeTreePath,
				Page:     page,
			})
		if err != nil {
			ctx.ServerError("CommitsByFileAndRange", err)
			return
		}

		// Process commits to attach user information
		processedCommits, err := processGitCommits(ctx, commits)
		if err != nil {
			ctx.ServerError("processGitCommits", err)
			return
		}

		ctx.Data["Commits"] = processedCommits
		historyTimes := make(map[string]time.Time, len(processedCommits))
		for _, c := range processedCommits {
			historyTimes[c.ID.String()] = changeTimes.of(c.Commit)
		}
		ctx.Data["HistoryChangeTimes"] = historyTimes
		ctx.Data["CommitsFromOtherArticles"] = commitsFromOtherArticles(ctx, processedCommits)
		ctx.Data["CommitCount"] = commitsCount
		ctx.Data["FileTreePath"] = readmeTreePath
		setHistoryPage(ctx, int(commitsCount), page, len(processedCommits))
	}
}

// commitsFromOtherArticles tells, by commit id, which changes of the History tab came
// from another article (#435 item 12): a commit is the article's own when its author may
// write to it (its owner, an organization's member, a collaborator, one of its
// maintainers) and, for a fork, when it was made after the fork was created; anything
// older came with the fork. A commit whose author has no account here is left as the
// article's own.
func commitsFromOtherArticles(ctx *context.Context, commits []*user_model.UserCommit) map[string]bool {
	repo := ctx.Repo.Repository
	canWrite := map[int64]bool{}
	result := make(map[string]bool, len(commits))
	for _, c := range commits {
		if repo.IsFork && repo.CreatedUnix > 0 && c.Author != nil && c.Author.When.Before(repo.CreatedUnix.AsTime()) {
			result[c.ID.String()] = true
			continue
		}
		if c.User == nil {
			continue
		}
		writes, ok := canWrite[c.User.ID]
		if !ok {
			writes = c.User.ID == repo.OwnerID
			if !writes {
				if perm, err := access_model.GetUserRepoPermission(ctx, repo, c.User); err == nil {
					writes = perm.CanWrite(unit.TypeCode)
				} else {
					log.Warn("GetUserRepoPermission of %d on %s: %v", c.User.ID, repo.FullName(), err)
				}
			}
			if !writes {
				// the article's maintainers (#445) edit it directly too
				if maintainer, err := repo_model.IsAcceptedArticleMaintainer(ctx, repo.ID, c.User.ID); err == nil {
					writes = maintainer
				} else {
					log.Warn("IsAcceptedArticleMaintainer of %d on %s: %v", c.User.ID, repo.FullName(), err)
				}
			}
			canWrite[c.User.ID] = writes
		}
		if !writes {
			result[c.ID.String()] = true
		}
	}
	return result
}

// readmeCommitsCount counts the commits of the default branch that changed the article's
// file, cached under the last of them (nil: not cached). That last commit is looked up
// from HEAD (GetCommitByPath) while the count runs on the default branch: the two agree
// because Gitea keeps HEAD on the default branch (SetDefaultBranch moves both).
func readmeCommitsCount(ctx *context.Context, gitRepo *git.Repository, branch, treePath string, lastCommit *git.Commit) (int64, error) {
	count := func() (int64, error) { return gitRepo.FileCommitsCount(branch, treePath) }
	if lastCommit == nil {
		return count()
	}
	return cache.GetInt64(fmt.Sprintf("article-readme-commits:%d:%s:%s", ctx.Repo.Repository.ID, treePath, lastCommit.ID.String()), count)
}

// setHistoryPage sets the History tab's pager and the range its footer shows ("51-100
// of 335", #435 item 13): the rows of this page, or none past the last page.
func setHistoryPage(ctx *context.Context, total, page, rows int) {
	pager := context.NewPagination(total, setting.Git.CommitsRangeSize, page, 5)
	pager.AddParamFromRequest(ctx.Req)
	ctx.Data["Page"] = pager
	ctx.Data["HistoryTotal"] = total
	if rows > 0 {
		first := (page-1)*setting.Git.CommitsRangeSize + 1
		ctx.Data["HistoryFirst"] = first
		ctx.Data["HistoryLast"] = first + rows - 1
	}
}

// articleForkRow is a row of the History tab's Forks listing (#435).
type articleForkRow struct {
	Repo *repo_model.Repository
	// HeadCommitID is the head of the fork's default branch, empty when unknown.
	HeadCommitID string
}

// listArticleForks sets the given page of the History tab's Forks listing: the direct
// forks of the article shown that the doer may see, the most recently updated first,
// with their branch heads as the branch table records them. A failed lookup is shown as
// such (ArticleForksError) rather than as an article without forks.
func listArticleForks(ctx *context.Context, page int) {
	forks, total, err := repo_service.FindForksByLatestUpdate(ctx, ctx.Repo.Repository, ctx.Doer,
		db.ListOptions{Page: page, PageSize: setting.Git.CommitsRangeSize})
	if err != nil {
		log.Error("FindForksByLatestUpdate for %s: %v", ctx.Repo.Repository.FullName(), err)
		ctx.Data["ArticleForksError"] = true
		return
	}
	forkList := repo_model.RepositoryList(forks)
	if err := forkList.LoadOwners(ctx); err != nil {
		log.Warn("LoadOwners for the forks of %s: %v", ctx.Repo.Repository.FullName(), err)
	}
	if err := forkList.LoadSubjects(ctx); err != nil {
		log.Warn("LoadSubjects for the forks of %s: %v", ctx.Repo.Repository.FullName(), err)
	}

	var heads map[int64]string
	if len(forks) > 0 { // (with no forks, the lookup's condition would be empty)
		repoBranches := make(map[int64]string, len(forks))
		for _, fork := range forks {
			repoBranches[fork.ID] = fork.DefaultBranch
		}
		if heads, err = git_model.FindBranchesByRepoAndBranchName(ctx, repoBranches); err != nil {
			log.Warn("branch heads of the forks of %s: %v", ctx.Repo.Repository.FullName(), err)
		}
	}

	rows := make([]*articleForkRow, 0, len(forks))
	for _, fork := range forks {
		rows = append(rows, &articleForkRow{Repo: fork, HeadCommitID: heads[fork.ID]})
	}
	ctx.Data["ArticleForks"] = rows
	setHistoryPage(ctx, int(total), page, len(rows))
}

// getReadmeContent reads content from a blob
func getReadmeContent(blob *git.Blob) ([]byte, io.ReadCloser, error) {
	dataRc, err := blob.DataAsync()
	if err != nil {
		return nil, nil, err
	}

	buf := make([]byte, 1024)
	n, _ := util.ReadAtMost(dataRc, buf)
	buf = buf[:n]

	return buf, dataRc, nil
}

// markupRender renders markup content
func markupRender(ctx *context.Context, rctx *markup.RenderContext, rd io.Reader) (*charset.EscapeStatus, template.HTML, error) {
	var buf bytes.Buffer
	err := markup.Render(rctx, rd, &buf)
	if err != nil {
		return nil, "", err
	}
	escapeStatus, content := charset.EscapeControlHTML(template.HTML(buf.String()), ctx.Locale)
	return escapeStatus, content, nil
}

// processGitCommits processes git commits to attach user information
func processGitCommits(ctx *context.Context, commits []*git.Commit) ([]*user_model.UserCommit, error) {
	// Validate commits with emails to attach user information
	userCommits, err := user_model.ValidateCommitsWithEmails(ctx, commits)
	if err != nil {
		return nil, err
	}
	return userCommits, nil
}

// articleCollaboratorsSummary words the line above the collaborators, counting who can edit
// the article (#461, figma "Collaborators – list" 7618:67561): "3 people can edit this
// article and approve change requests: you, 1 collaborator and 1 waiting invite." A
// delegate is "you" next to the owner, and is told what they may do (#477, figma "NEW ·
// Delegate – Collaborators" 8020:64472): "…: JaneZ (owner), you and 1 waiting invite. You
// can invite and remove Maintainers."
func articleCollaboratorsSummary(ctx *context.Context, isRepoOwner bool, collaborators []*repo_model.ArticleCollaborator) template.HTML {
	accepted, pending := 0, 0
	for _, c := range collaborators {
		switch {
		case ctx.Doer != nil && c.UserID == ctx.Doer.ID:
			// the doer is "you", counted apart
		case c.IsPending():
			pending++
		default:
			accepted++
		}
	}

	you := ctx.Locale.TrString("repo.settings.article_collaborators_summary_you")
	parts := []string{you}
	if !isRepoOwner {
		parts = []string{ctx.Locale.TrString("repo.settings.article_collaborators_summary_owner", ctx.Repo.Repository.Owner.DisplayName()), you}
	}
	if accepted > 0 {
		parts = append(parts, ctx.Locale.TrString(util.Iif(accepted == 1, "repo.settings.article_collaborators_count_1", "repo.settings.article_collaborators_count_n"), accepted))
	}
	if pending > 0 {
		parts = append(parts, ctx.Locale.TrString(util.Iif(pending == 1, "repo.settings.article_collaborators_waiting_1", "repo.settings.article_collaborators_waiting_n"), pending))
	}
	list := parts[0]
	if len(parts) > 1 {
		list = ctx.Locale.TrString("repo.settings.article_collaborators_summary_and", strings.Join(parts[:len(parts)-1], ", "), parts[len(parts)-1])
	}

	// Tr escapes the list, which holds the owner's name
	summary := ctx.Locale.Tr("repo.settings.article_collaborators_summary", len(collaborators)+1, list)
	if !isRepoOwner {
		summary += " " + ctx.Locale.Tr("repo.settings.article_collaborators_summary_delegate")
	}
	return summary
}

// prepareSourceRequests sets ctx.Data["SourceRequests"], a *moderation_service.OwnerSourceRequests,
// when moderators asked for sources on the article and the viewer is its owner or an
// accepted maintainer; its markup is the frontend's. Nobody else learns of the request, and an
// older version of the article doesn't show it. raw is the README as it is shown, nil when it
// can't be. It returns whether there is a request. A failure is only logged: the article is
// still shown.
func prepareSourceRequests(ctx *context.Context, gitRepo *git.Repository, raw []byte) bool {
	if !setting.Moderation.Enabled || ctx.Data["IsArticleEditor"] != true || ctx.Repo.BranchName != ctx.Repo.Repository.DefaultBranch {
		return false
	}
	requests, err := moderation_service.FindOwnerSourceRequests(ctx, ctx.Repo.Repository, gitRepo, raw)
	if err != nil {
		log.Error("FindOwnerSourceRequests of %s: %v", ctx.Repo.Repository.FullName(), err)
		return false
	}
	if requests == nil {
		return false
	}
	ctx.Data["SourceRequests"] = requests
	return true
}

// prepareArticleCollaboratorsData sets up what the doer may do with the article
// collaborators, the Accept/Decline banner of a pending invitation and, in the settings
// mode, the collaborator list. It returns whether the doer may manage the collaborators,
// and ok false when the response was written.
func prepareArticleCollaboratorsData(ctx *context.Context, isRepoOwner bool, mode string) (canManage, ok bool) {
	repo := ctx.Repo.Repository

	// one lookup serves both the permission and the pending invitation banner
	var doerCollaborator *repo_model.ArticleCollaborator
	if ctx.Doer != nil && !isRepoOwner {
		var err error
		doerCollaborator, err = repo_model.GetArticleCollaborator(ctx, repo.ID, ctx.Doer.ID)
		if err != nil {
			ctx.ServerError("GetArticleCollaborator", err)
			return false, false
		}
	}

	collaboratorPerm := repo_service.NewArticleCollaboratorPermission(isRepoOwner, doerCollaborator)
	ctx.Data["ArticleCollaboratorPerm"] = collaboratorPerm
	ctx.Data["CanManageArticleCollaborators"] = collaboratorPerm.CanManage

	if doerCollaborator != nil && doerCollaborator.IsPending() && !repo.IsArchived {
		if err := doerCollaborator.LoadInviter(ctx); err != nil {
			ctx.ServerError("LoadInviter", err)
			return false, false
		}
		ctx.Data["PendingArticleCollaboratorInvite"] = doerCollaborator
	}
	// the people who edit the article directly (repo_service.CheckForkOnEditPermissions)
	ctx.Data["IsArticleEditor"] = isRepoOwner || (doerCollaborator != nil && doerCollaborator.IsAccepted())

	if mode != "settings" || !collaboratorPerm.CanManage {
		return collaboratorPerm.CanManage, true
	}

	collaborators, err := repo_model.ListArticleCollaborators(ctx, repo.ID)
	if err != nil {
		ctx.ServerError("ListArticleCollaborators", err)
		return false, false
	}
	ctx.Data["ArticleCollaborators"] = collaborators

	ctx.Data["ArticleCollaboratorsSummary"] = articleCollaboratorsSummary(ctx, isRepoOwner, collaborators)

	// a delegate only has the collaborators section, the owner lands on it when coming
	// back from a collaborator action
	section := "general"
	if !isRepoOwner || ctx.FormString("section") == "collaborators" {
		section = "collaborators"
	}
	ctx.Data["ArticleSettingsSection"] = section
	return true, true
}

// prepareArticleForkOnEditData sets up context data for fork-on-edit workflow
// This determines whether the user can edit directly, needs to fork, or already has a fork
func prepareArticleForkOnEditData(ctx *context.Context) {
	// Default values
	ctx.Data["NeedsFork"] = false
	ctx.Data["HasExistingFork"] = false
	ctx.Data["ExistingFork"] = nil
	ctx.Data["ExistingForkArchived"] = false
	ctx.Data["IsRepoOwner"] = false
	ctx.Data["CanEditDirectly"] = false
	ctx.Data["IsArticleMaintainer"] = false
	ctx.Data["BlockedByOwnArticle"] = false
	ctx.Data["OwnRepoForSubject"] = nil
	ctx.Data["CanSubmitChangeRequest"] = false
	ctx.Data["ForkOnlyArticle"] = false
	ctx.Data["ForkOnlyOwnerName"] = ""

	perms, err := repo_service.CheckForkOnEditPermissions(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("CheckForkOnEditPermissions", err)
		return
	}

	// Map permissions to context data
	ctx.Data["IsRepoOwner"] = perms.IsRepoOwner
	ctx.Data["CanEditDirectly"] = perms.CanEditDirectly
	ctx.Data["IsArticleMaintainer"] = perms.IsArticleMaintainer
	ctx.Data["BlockedByOwnArticle"] = perms.BlockedBySubject
	ctx.Data["OwnRepoForSubject"] = perms.OwnRepoForSubject
	ctx.Data["HasExistingFork"] = perms.HasExistingFork
	ctx.Data["ExistingFork"] = perms.ExistingFork
	ctx.Data["ExistingForkArchived"] = perms.ExistingForkArchived
	ctx.Data["NeedsFork"] = perms.NeedsFork
	ctx.Data["CanSubmitChangeRequest"] = perms.CanSubmitChangeRequest
	// #156: nobody reviews the change requests of this article, editing it forks it
	ctx.Data["ForkOnlyArticle"] = perms.ForkOnly
	ctx.Data["ForkOnlyOwnerName"] = perms.ForkOnlyOwnerName
}
