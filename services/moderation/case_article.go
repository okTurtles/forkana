// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"strconv"

	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/util"
)

// CaseHighlight is a reported passage to mark in the rendered article: its source range, and
// who quoted it ("" when the reporters are withheld from the doer).
type CaseHighlight struct {
	Range    string `json:"range"`
	Reporter string `json:"reporter"`
}

// CaseArticle is the case's article rendered for "Show current article" (or as reported).
type CaseArticle struct {
	HTML       template.HTML   `json:"html"`
	CommitSHA  string          `json:"commit"`
	Highlights []CaseHighlight `json:"highlights"` // only reports made on this very revision
}

// CaseCompare is "Compare full article": the README from the revision the case was reported on
// to the article now, in changes ("Change 1 of 3" is a hunk).
type CaseCompare struct {
	From  string     `json:"from"`
	To    string     `json:"to"`
	Hunks []DiffHunk `json:"hunks"`
	// Unavailable: the README can't be read at one end (gone, or too large to compare).
	Unavailable bool `json:"unavailable"`
}

// caseArticle is the article of a case, opened for reading: its repository, the head of its
// default branch, and the revision the case was reported on.
type caseArticle struct {
	repo        *repo_model.Repository
	gitRepo     *git.Repository
	head        *git.Commit
	reportedSHA string
	subs        []*moderation_model.Submission
}

// openCaseArticle opens the case's article. It is NotExist when the case isn't about an
// article, or the article or its default branch is gone. The caller closes gitRepo.
func openCaseArticle(ctx context.Context, c *moderation_model.Case) (*caseArticle, error) {
	if c.TargetRepoID == 0 {
		return nil, util.NewNotExistErrorf("case %d isn't about an article", c.IssueID)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, c.TargetRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, util.NewNotExistErrorf("the article of case %d is gone", c.IssueID)
	} else if err != nil {
		return nil, fmt.Errorf("get case article: %w", err)
	}
	gitRepo, err := gitrepo.OpenRepository(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("open the article's repository: %w", err)
	}
	a := &caseArticle{repo: repo, gitRepo: gitRepo}
	if a.head, err = gitRepo.GetBranchCommit(repo.DefaultBranch); err != nil {
		gitRepo.Close()
		if errors.Is(err, util.ErrNotExist) {
			return nil, util.NewNotExistErrorf("the article of case %d has no %s", c.IssueID, repo.DefaultBranch)
		}
		return nil, fmt.Errorf("get the article's %s: %w", repo.DefaultBranch, err)
	}
	if a.subs, err = moderation_model.FindSubmissionsByCase(ctx, c.IssueID); err != nil {
		gitRepo.Close()
		return nil, fmt.Errorf("find case submissions: %w", err)
	}
	if a.reportedSHA, err = reportedCommit(ctx, c, a.subs, a.head); err != nil {
		gitRepo.Close()
		return nil, err
	}
	return a, nil
}

// RenderCaseArticle renders the case's article now, or at the revision it was reported on, with
// the exact passages reported on that revision to highlight. It is NotExist when the article,
// the revision or its README is gone.
func RenderCaseArticle(ctx context.Context, doer *user_model.User, c *moderation_model.Case, reported bool) (*CaseArticle, error) {
	a, err := openCaseArticle(ctx, c)
	if err != nil {
		return nil, err
	}
	defer a.gitRepo.Close()
	sha := a.head.ID.String()
	if reported {
		sha = a.reportedSHA
	}
	raw, ok, err := readArticleRevision(a.gitRepo, sha)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, util.NewNotExistErrorf("the article of case %d has no README at %q", c.IssueID, sha)
	}
	html, err := renderArticleAt(ctx, a.repo, sha, raw)
	if err != nil {
		return nil, err
	}
	out := &CaseArticle{HTML: html, CommitSHA: sha, Highlights: []CaseHighlight{}}

	// Reporters stay anonymous to the author: on the doer's own article, no names.
	withheld := c.TargetUserID == doer.ID || a.repo.OwnerID == doer.ID
	var reporterIDs []int64
	for _, s := range a.subs {
		if s.AnchorStatus == moderation_model.AnchorExact && s.CommitSHA == sha {
			reporterIDs = append(reporterIDs, s.ReporterID)
		}
	}
	users := map[int64]*user_model.User{}
	if !withheld && len(reporterIDs) > 0 {
		if users, err = user_model.GetUsersMapByIDs(ctx, reporterIDs); err != nil {
			return nil, fmt.Errorf("load reporters: %w", err)
		}
	}
	for _, s := range a.subs {
		if s.AnchorStatus != moderation_model.AnchorExact || s.CommitSHA != sha {
			continue
		}
		h := CaseHighlight{Range: strconv.FormatInt(s.SourceStart, 10) + "-" + strconv.FormatInt(s.SourceEnd, 10)}
		if u := users[s.ReporterID]; u != nil {
			h.Reporter = u.Name
		}
		out.Highlights = append(out.Highlights, h)
	}
	return out, nil
}

// CompareCaseArticle compares the whole README from the revision the case was reported on to
// the article now. It is NotExist when the case isn't about an article or the article is gone.
func CompareCaseArticle(ctx context.Context, c *moderation_model.Case) (*CaseCompare, error) {
	a, err := openCaseArticle(ctx, c)
	if err != nil {
		return nil, err
	}
	defer a.gitRepo.Close()
	out := &CaseCompare{From: a.reportedSHA, To: a.head.ID.String(), Hunks: []DiffHunk{}}
	before, beforeOK, err := readArticleRevision(a.gitRepo, a.reportedSHA)
	if err != nil {
		return nil, err
	}
	after, afterOK, err := readArticleRevision(a.gitRepo, out.To)
	if err != nil {
		return nil, err
	}
	if !beforeOK || !afterOK {
		out.Unavailable = true
		return out, nil
	}
	// the whole README needs no parse: only a heading or the introduction does
	beforeLines, _ := newArticleLines(before, nil).part(moderation_model.SectionWholeArticle)
	afterLines, _ := newArticleLines(after, nil).part(moderation_model.SectionWholeArticle)
	if hunks := lineDiff(beforeLines, afterLines, diffContext); hunks != nil {
		out.Hunks = hunks
	}
	return out, nil
}
