// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"html/template"
	"strconv"

	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/markup/markdown"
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
}

// openCaseArticle opens a case's article: the page and the two dialogs read it through here, so
// they agree on what "as reported" is (reportedCommit). It is NotExist when the article's git
// repository or its default branch is gone. The caller closes gitRepo.
func openCaseArticle(ctx context.Context, repo *repo_model.Repository, first *moderation_model.Submission, subs []*moderation_model.Submission) (_ *caseArticle, err error) {
	gitRepo, err := gitrepo.OpenRepository(ctx, repo)
	if err != nil {
		return nil, fmt.Errorf("open the article's repository: %w", err)
	}
	defer func() {
		if err != nil {
			gitRepo.Close()
		}
	}()
	a := &caseArticle{repo: repo, gitRepo: gitRepo}
	if a.head, err = gitRepo.GetBranchCommit(repo.DefaultBranch); err != nil {
		return nil, fmt.Errorf("get the article's %s: %w", repo.DefaultBranch, err)
	}
	if a.reportedSHA, err = reportedCommit(ctx, gitRepo, a.head, first, subs); err != nil {
		return nil, err
	}
	return a, nil
}

// loadCaseArticle opens the article of a case for the dialogs, with the case's submissions. It
// is NotExist when the case isn't about an article or the article is gone.
func loadCaseArticle(ctx context.Context, c *moderation_model.Case) (*caseArticle, []*moderation_model.Submission, error) {
	if c.TargetRepoID == 0 {
		return nil, nil, util.NewNotExistErrorf("case %d isn't about an article", c.IssueID)
	}
	repo, err := repo_model.GetRepositoryByID(ctx, c.TargetRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, nil, util.NewNotExistErrorf("the article of case %d is gone", c.IssueID)
	} else if err != nil {
		return nil, nil, fmt.Errorf("get case article: %w", err)
	}
	reports, subs, err := caseReportsAndSubmissions(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	a, err := openCaseArticle(ctx, repo, firstSubmission(reports, subs), subs)
	if err != nil {
		return nil, nil, err
	}
	return a, subs, nil
}

// RenderCaseArticle renders the case's article now, or at the revision it was reported on, with
// the exact passages reported on that revision to highlight. It is NotExist when the article,
// the revision or its README is gone.
func RenderCaseArticle(ctx context.Context, doer *user_model.User, c *moderation_model.Case, reported bool) (*CaseArticle, error) {
	a, subs, err := loadCaseArticle(ctx, c)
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

	var exact []*moderation_model.Submission
	var reporterIDs []int64
	for _, s := range subs {
		if s.AnchorStatus == moderation_model.AnchorExact && s.CommitSHA == sha {
			exact = append(exact, s)
			reporterIDs = append(reporterIDs, s.ReporterID)
		}
	}
	users := map[int64]*user_model.User{}
	if !reportersWithheld(doer, c, a.repo.OwnerID) && len(reporterIDs) > 0 {
		if users, err = user_model.GetUsersMapByIDs(ctx, reporterIDs); err != nil {
			return nil, fmt.Errorf("load reporters: %w", err)
		}
	}
	for _, s := range exact {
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
	a, _, err := loadCaseArticle(ctx, c)
	if err != nil {
		return nil, err
	}
	defer a.gitRepo.Close()
	out := &CaseCompare{From: a.reportedSHA, To: a.head.ID.String(), Hunks: []DiffHunk{}}
	before, beforeOK, err := readArticleRevision(a.gitRepo, a.reportedSHA)
	if err != nil {
		return nil, err
	}
	if out.From == out.To {
		out.Unavailable = !beforeOK // nothing changed since the report
		return out, nil
	}
	after, afterOK, err := readArticleRevision(a.gitRepo, out.To)
	if err != nil {
		return nil, err
	}
	if !beforeOK || !afterOK {
		out.Unavailable = true
		return out, nil
	}
	// parsed only for the headings: the whole README is every line
	marked := func(raw []byte) []CaseLine {
		a := newArticleLines(raw, markdown.SourceBlocks(ctx, raw))
		lines, _ := a.part(moderation_model.SectionWholeArticle)
		return a.markHeadings(lines)
	}
	if hunks := lineDiff(marked(before), marked(after), diffContext); hunks != nil {
		out.Hunks = hunks
	}
	return out, nil
}
