// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/globallock"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/util"
)

// ChangePartResult is what ChangeCasePart did.
type ChangePartResult struct {
	// Case is the case the reports are in now: the moved case, or the one it was merged into.
	Case *moderation_model.Case
	// Merged is set when an open case for the same reason on the new part existed: the
	// changed case was merged into it and closed.
	Merged bool
}

// ErrCannotAct refuses Change part on a case the doer can't act on: their own (about their
// article or them, or reported by them), or an escalated one when they aren't a site admin.
var ErrCannotAct = errors.New("you can't act on this case")

// ChangeCasePart moves an open case reported on the wrong part of its article to another part
// (Change part, foundations decisions 13). Section is a heading id of the article's current
// README, moderation_model.SectionIntro or moderation_model.SectionWholeArticle. When the
// article already has an open case for the same reason on that part, the case is merged into
// it: its reports move there, and it closes with ResolutionMerged.
//
// Any moderator who can act on the case can change its part; they don't have to hold it. It
// is refused with ErrCannotAct on the doer's own cases and, for a moderator who isn't a site
// admin, on an escalated case; with ErrCaseClosed on a closed one. It clears the case's
// attention (a moderator's action, foundations decisions 12) and doesn't restart its
// assignment timer (an edit of the part, queue-take decisions).
func ChangeCasePart(ctx context.Context, doer *user_model.User, caseIssueID int64, section string) (*ChangePartResult, error) {
	isModerator, err := IsModerator(ctx, doer)
	if err != nil {
		return nil, fmt.Errorf("check moderator: %w", err)
	}
	if !isModerator {
		return nil, util.NewPermissionDeniedErrorf("only moderators can change a case's part")
	}
	c, err := moderation_model.GetCase(ctx, caseIssueID)
	if err != nil {
		return nil, fmt.Errorf("get case %d: %w", caseIssueID, err)
	}
	if c == nil || c.TargetRepoID == 0 {
		return nil, util.NewNotExistErrorf("case %d isn't a case on an article", caseIssueID)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, c.TargetRepoID)
	if err != nil {
		return nil, fmt.Errorf("get case article: %w", err)
	}
	title, err := partTitle(ctx, repo, section)
	if err != nil {
		return nil, err
	}

	// The same lock as SubmitReport: no report files into either case while it moves.
	release, err := globallock.Lock(ctx, articleLockKey(c.TargetRepoID))
	if err != nil {
		return nil, fmt.Errorf("lock the article's cases: %w", err)
	}
	defer release()

	role := moderation_model.ActorModerator
	if doer.IsAdmin {
		role = moderation_model.ActorAdmin
	}
	var result *ChangePartResult
	var touched []int64
	err = db.WithTx(ctx, func(ctx context.Context) error {
		result, touched = nil, nil
		c, err := moderation_model.GetCase(ctx, caseIssueID) // again, under the lock
		if err != nil {
			return fmt.Errorf("get case %d: %w", caseIssueID, err)
		}
		if c == nil {
			return util.NewNotExistErrorf("case %d no longer exists", caseIssueID)
		}
		issue, err := issues_model.GetIssueByID(ctx, c.IssueID)
		if err != nil {
			return fmt.Errorf("get case issue: %w", err)
		}
		if issue.IsClosed {
			return ErrCaseClosed
		}
		if err := checkCanAct(ctx, doer, c); err != nil {
			return err
		}
		if c.SectionAnchor == section {
			result = &ChangePartResult{Case: c}
			return nil
		}
		into, err := moderation_model.FindOpenCase(ctx, c.TargetRepoID, section, c.Reason)
		if err != nil {
			return fmt.Errorf("find the case on the new part: %w", err)
		}
		touched = append(touched, c.IssueID)
		if into == nil {
			return moveCase(ctx, doer, role, c, issue, repo, section, title, &result)
		}
		touched = append(touched, into.IssueID)
		return mergeCase(ctx, doer, role, c, issue, into, &result)
	})
	if err != nil {
		return nil, err
	}
	for _, id := range touched {
		issue_indexer.UpdateIssueIndexer(ctx, id)
	}
	return result, nil
}

func moveCase(ctx context.Context, doer *user_model.User, role moderation_model.ActorRole, c *moderation_model.Case, issue *issues_model.Issue, repo *repo_model.Repository, section, title string, result **ChangePartResult) error {
	from := c.SectionAnchor
	if err := moderation_model.SetCasePart(ctx, c.IssueID, section, title); err != nil {
		return fmt.Errorf("set case part: %w", err)
	}
	c.SectionAnchor, c.SectionTitle = section, title
	if err := moderation_model.ClearAttention(ctx, c.IssueID); err != nil {
		return fmt.Errorf("clear attention: %w", err)
	}
	c.Attention = ""
	if err := repo.LoadOwner(ctx); err != nil {
		return fmt.Errorf("load article owner: %w", err)
	}
	if err := repo.LoadSubject(ctx); err != nil {
		return fmt.Errorf("load article subject: %w", err)
	}
	// Set directly rather than through ChangeIssueTitle, which adds cross-references.
	issue.Title = caseTitle(repo, section, title, c.Reason)
	if err := issues_model.UpdateIssueCols(ctx, issue, "name"); err != nil {
		return fmt.Errorf("set case title: %w", err)
	}
	if err := moderation_model.InsertAudit(ctx, &moderation_model.Audit{
		ActorID:      doer.ID,
		ActorRole:    role,
		Action:       moderation_model.AuditPartChanged,
		CaseIssueID:  c.IssueID,
		TargetUserID: c.TargetUserID,
		TargetRepoID: c.TargetRepoID,
		Reason:       c.Reason,
		Summary:      util.EllipsisDisplayString("from:"+from, moderation_model.MaxAuditSummaryLength),
	}); err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	*result = &ChangePartResult{Case: c}
	return nil
}

// mergeCase moves a case's reports into the open case for the same reason on the new part,
// then closes it as merged. The merged case's own state (WaitingOn, Attention, Decision and
// ReporterNote) isn't carried over: the open case it joins already has its own, and the
// merged case stays readable. A reporter can then have two pending reports for the reason in
// that case. The close is the model-level one, without notifications: the cases repository
// is unwatched, and the indexer is updated after the commit.
func mergeCase(ctx context.Context, doer *user_model.User, role moderation_model.ActorRole, c *moderation_model.Case, issue *issues_model.Issue, into *moderation_model.Case, result **ChangePartResult) error {
	intoIssue, err := issues_model.GetIssueByID(ctx, into.IssueID)
	if err != nil {
		return fmt.Errorf("get merged-into case issue: %w", err)
	}
	reports, err := moderation_model.FindReportsByCase(ctx, c.IssueID)
	if err != nil {
		return fmt.Errorf("find case reports: %w", err)
	}
	reportIssueIDs := make([]int64, len(reports))
	for i, r := range reports {
		reportIssueIDs[i] = r.IssueID
	}
	reportIssues, err := issues_model.GetIssuesByIDs(ctx, reportIssueIDs)
	if err != nil {
		return fmt.Errorf("get report issues: %w", err)
	}
	// The case dependencies follow the reports: the merged case can then close, and the case
	// it was merged into can't close before they are decided.
	for _, reportIssue := range reportIssues {
		if err := detachReport(ctx, doer, issue, reportIssue); err != nil {
			return fmt.Errorf("unlink report from case: %w", err)
		}
		if err := issues_model.CreateIssueDependency(ctx, doer, intoIssue, reportIssue); err != nil && !issues_model.IsErrDependencyExists(err) {
			return fmt.Errorf("link report to case: %w", err)
		}
	}
	requested, err := loadSourcesRequested(ctx, c)
	if err != nil {
		return err
	}
	if requested {
		if err := endSourceRequest(ctx, c.IssueID); err != nil {
			return err
		}
	}
	if err := moderation_model.MoveReports(ctx, c.IssueID, into.IssueID); err != nil {
		return fmt.Errorf("move reports: %w", err)
	}
	if err := moderation_model.MarkMerged(ctx, c.IssueID, into.IssueID); err != nil {
		return fmt.Errorf("mark case merged: %w", err)
	}
	if err := issue.LoadRepo(ctx); err != nil {
		return fmt.Errorf("load cases repository: %w", err)
	}
	labels, err := coreLabelsByName(ctx, issue.Repo.OwnerID)
	if err != nil {
		return err
	}
	// The label projection of Resolution (foundations decisions 1.2).
	if err := issues_model.NewIssueLabel(ctx, issue, labels[moderation_model.LabelResolutionMerged], doer); err != nil {
		return fmt.Errorf("set merged label: %w", err)
	}
	if _, err := issues_model.CloseIssue(ctx, issue, doer); err != nil {
		return fmt.Errorf("close merged case: %w", err)
	}
	if err := updateCasePriority(ctx, intoIssue, into); err != nil {
		return err
	}
	if err := moderation_model.InsertAudit(ctx, &moderation_model.Audit{
		ActorID:      doer.ID,
		ActorRole:    role,
		Action:       moderation_model.AuditMerged,
		CaseIssueID:  c.IssueID,
		TargetUserID: c.TargetUserID,
		TargetRepoID: c.TargetRepoID,
		Reason:       c.Reason,
		Summary:      "into:" + strconv.FormatInt(into.IssueID, 10),
	}); err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	*result = &ChangePartResult{Case: into, Merged: true}
	return nil
}

// checkCanAct refuses with ErrCannotAct an action on a case the doer can't act on: their own
// (about their article or them, or reported by them: they mustn't steer its review), or an
// escalated one for a moderator who isn't a site admin. The queue's CanAct, under the case's
// lock.
func checkCanAct(ctx context.Context, doer *user_model.User, c *moderation_model.Case) error {
	if c.NeedsAdmin && !doer.IsAdmin {
		return ErrCannotAct
	}
	own, err := moderation_model.OwnCaseIssueIDs(ctx, doer.ID, []int64{c.IssueID})
	if err != nil {
		return fmt.Errorf("find own cases: %w", err)
	}
	if own.Contains(c.IssueID) {
		return ErrCannotAct
	}
	return nil
}

// partTitle checks a part against the article's parts now, the ones the case page offers
// (ArticleParts), and returns its title: "" for the whole article and the introduction, or the
// heading's text. The introduction is only a part when something comes before the first
// heading; the whole article always is.
func partTitle(ctx context.Context, repo *repo_model.Repository, section string) (string, error) {
	if section == moderation_model.SectionWholeArticle {
		return "", nil
	}
	if err := checkSectionAnchor(section); err != nil { // SectionIntro is never too long
		return "", err
	}
	_, parts, err := ArticleFormParts(ctx, repo, "")
	if err != nil {
		return "", err
	}
	for _, p := range parts {
		if p.ID == section {
			return p.Title, nil
		}
	}
	return "", invalid("the article has no part %q", section)
}

// The kinds of part a report can be about.
const (
	PartIntro   = "intro"
	PartSection = "section"
	PartWhole   = "whole"
)

// ArticlePart is one choice of the report form's "Which part?" field.
type ArticlePart struct {
	// ID is what a report sends as its section: a heading id, SectionIntro, or
	// SectionWholeArticle ("") for the whole article.
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Title string `json:"title"` // the heading's text; "" for the introduction and the whole article
}

// ArticleParts returns the parts of an article a report can be about, in article order: the
// introduction (only when there is a block before the first heading), each heading, then the
// whole article. A section report is checked against the same list, so whatever the form
// offers is accepted. A heading whose id is too long to be a case key, or is the introduction's
// (written as {#:intro}), is left out; the whole article can still be reported.
func ArticleParts(blocks []markdown.SourceBlock) []ArticlePart {
	var parts []ArticlePart
	for _, b := range blocks {
		if b.SectionAnchor == "" {
			parts = append(parts, ArticlePart{ID: moderation_model.SectionIntro, Kind: PartIntro})
			break
		}
	}
	seen := map[string]bool{}
	for _, b := range blocks {
		if b.Kind != "heading" || b.SectionAnchor == "" || seen[b.SectionAnchor] ||
			b.SectionAnchor == moderation_model.SectionIntro || checkSectionAnchor(b.SectionAnchor) != nil {
			continue
		}
		seen[b.SectionAnchor] = true
		parts = append(parts, ArticlePart{ID: b.SectionAnchor, Kind: PartSection, Title: headingTitle(blocks, b.SectionAnchor)})
	}
	return append(parts, ArticlePart{ID: moderation_model.SectionWholeArticle, Kind: PartWhole})
}

// ArticleFormParts returns the parts of the article at a commit, and that commit: sha, or the
// head of the default branch when sha is "". A commit that isn't a full id or isn't in the
// article's repository is an invalid report.
func ArticleFormParts(ctx context.Context, repo *repo_model.Repository, sha string) (string, []ArticlePart, error) {
	var raw []byte
	if sha != "" {
		if !isFullCommitID(sha) {
			return "", nil, invalid("commit must be a full commit ID")
		}
		var err error
		if raw, _, err = readArticleAt(ctx, repo, sha); err != nil {
			return "", nil, err
		}
	} else {
		gitRepo, err := gitrepo.OpenRepository(ctx, repo)
		if err != nil {
			return "", nil, fmt.Errorf("open repository: %w", err)
		}
		defer gitRepo.Close()
		commit, err := gitRepo.GetBranchCommit(repo.DefaultBranch)
		if err != nil {
			return "", nil, fmt.Errorf("get the article's %s: %w", repo.DefaultBranch, err)
		}
		if raw, _, err = readArticleOf(commit); err != nil {
			return "", nil, err
		}
		sha = commit.ID.String()
	}
	return sha, ArticleParts(markdown.SourceBlocks(ctx, raw)), nil
}

// reportedPart is the part a case key stands for: the whole article, the introduction, or the
// section whose heading title is given.
func reportedPart(section, title string) ArticlePart {
	switch section {
	case moderation_model.SectionWholeArticle:
		return ArticlePart{ID: section, Kind: PartWhole}
	case moderation_model.SectionIntro:
		return ArticlePart{ID: section, Kind: PartIntro}
	default:
		return ArticlePart{ID: section, Kind: PartSection, Title: title}
	}
}
