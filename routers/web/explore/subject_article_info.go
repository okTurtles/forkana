// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package explore

import (
	"bytes"
	"net/http"
	"regexp"
	"strings"

	access_model "code.gitea.io/gitea/models/perm/access"
	"code.gitea.io/gitea/models/renderhelper"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/models/unit"
	"code.gitea.io/gitea/modules/git"
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/markup"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/services/context"

	"golang.org/x/net/html"
)

// The articles whose sources SubjectArticles counts, each one a README read from git: the
// three the subject search shows ("detail=1", review #4), or the first ten once it shows them
// all ("detail=all", CI review #14). Further articles are listed without a count.
const (
	articleSourcesShown = 3
	articleSourcesAll   = 10
)

// requireSignedInJSON answers 401 with a JSON message when the doer isn't signed in, and
// reports whether the handler may go on. The article lists and sections are for the article
// editor's link tools, which a signed-out reader can open too (the logged-out Edit tab):
// reqSignIn's redirect would set the post-login redirect_to cookie to this JSON URL and send
// the tool the login page, so the tools get a 401 they can show as "sign in" instead
// (Pedro's review, 3; review of 2026-12-14, #2).
func requireSignedInJSON(ctx *context.Context) bool {
	if ctx.IsSigned {
		return true
	}
	ctx.JSON(http.StatusUnauthorized, map[string]any{"message": "sign in to see the articles"})
	return false
}

// readArticleReadme returns the README of the owner's article in the subject, if the doer may
// read it; ok is false when there is no such article to show. The subject is the one the
// caller loaded: a list of its articles doesn't look it up again for each (Pedro's review, 3).
func readArticleReadme(ctx *context.Context, subject *repo_model.Subject, owner string) (repo *repo_model.Repository, content string, ok bool, err error) {
	repo, err = repo_model.GetArticleByOwnerAndSubject(ctx, owner, subject)
	if err != nil {
		if repo_model.IsErrRepoNotExist(err) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	if repo.IsTombstone() || repo.IsEmpty {
		return nil, "", false, nil
	}
	perm, err := access_model.GetUserRepoPermission(ctx, repo, ctx.Doer)
	if err != nil {
		return nil, "", false, err
	}
	if !perm.CanRead(unit.TypeCode) {
		return nil, "", false, nil
	}
	gitRepo, err := gitrepo.OpenRepository(ctx, repo)
	if err != nil {
		return nil, "", false, err
	}
	defer gitRepo.Close()
	// a missing branch or README is an article with nothing to show; any other failure is an
	// error, not "no sections" (CI review #19)
	commit, err := gitRepo.GetBranchCommit(repo.DefaultBranch)
	if err != nil {
		if git.IsErrNotExist(err) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	// read through the blob: its buffer grows with the content, where commit.GetFileContent sets
	// the whole size limit aside first (20 MiB by default, for each article; Pedro's review, 1).
	// An article longer than MaxDisplayFileSize, which the article page doesn't show in full
	// either, is read up to that size: its sections and its source count then stop there
	// (review of 2026-12-14, #15).
	entry, err := commit.GetTreeEntryByPath("README.md")
	if err != nil {
		if git.IsErrNotExist(err) {
			return nil, "", false, nil
		}
		return nil, "", false, err
	}
	content, err = entry.Blob().GetBlobContent(setting.UI.MaxDisplayFileSize)
	if err != nil {
		return nil, "", false, err
	}
	return repo, content, true, nil
}

var (
	footnoteDefinitionRe = regexp.MustCompile(`^ {0,3}\[\^([^\]\s]+)\]:`)
	footnoteReferenceRe  = regexp.MustCompile(`\[\^([^\]\s]+)\]`)
	fenceRe              = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")
	codeSpanRe           = regexp.MustCompile("(`+)")
)

// blankCodeSpans blanks the inline code of a line, where "[^1]" is text: a run of backticks up
// to the next run of the same length (as footnote-markdown.ts's stripCodeSpans).
func blankCodeSpans(line string) string {
	b := []byte(line)
	runs := codeSpanRe.FindAllStringIndex(line, -1)
	for i := 0; i < len(runs); i++ {
		open := runs[i]
		for j := i + 1; j < len(runs); j++ {
			if runs[j][1]-runs[j][0] == open[1]-open[0] {
				for k := open[0]; k < runs[j][1]; k++ {
					b[k] = ' '
				}
				i = j
				break
			}
		}
	}
	return string(b)
}

// countCitedSources counts the sources an article cites as its References list shows them
// (issue #399): its footnote definitions that the text refers to. It reads the Markdown as
// the editor does (footnote-markdown.ts): fenced code (closed by a fence of the same kind, at
// least as long, alone on its line), inline code and escaped references ("\[^1]") are not
// references, nor are the definition lines (CI review #12).
func countCitedSources(content string) int {
	defined := map[string]bool{}
	var uses []string
	fence := ""
	for line := range strings.SplitSeq(content, "\n") {
		if fence != "" {
			if m := fenceRe.FindStringSubmatch(line); m != nil && m[1][0] == fence[0] && len(m[1]) >= len(fence) && strings.TrimSpace(line) == m[1] {
				fence = ""
			}
			continue
		}
		if m := fenceRe.FindStringSubmatch(line); m != nil {
			fence = m[1]
			continue
		}
		if m := footnoteDefinitionRe.FindStringSubmatch(line); m != nil {
			defined[m[1]] = true
			continue
		}
		text := blankCodeSpans(line)
		for _, m := range footnoteReferenceRe.FindAllStringSubmatchIndex(text, -1) {
			backslashes := 0
			for i := m[0] - 1; i >= 0 && line[i] == '\\'; i-- {
				backslashes++
			}
			if backslashes%2 == 0 {
				uses = append(uses, text[m[2]:m[3]])
			}
		}
	}
	cited := map[string]bool{}
	for _, label := range uses {
		if defined[label] {
			cited[label] = true
		}
	}
	return len(cited)
}

// articleHeading is a section of an article, as SubjectHeadings lists it.
type articleHeading struct {
	Level  int    `json:"level"`
	Text   string `json:"text"`
	Anchor string `json:"anchor"` // the fragment of a link to it, without "user-content-"
}

// extractHeadings reads the headings of rendered Markdown: their level, text and id.
func extractHeadings(rendered string) []articleHeading {
	doc, err := html.Parse(strings.NewReader(rendered))
	if err != nil {
		return nil
	}
	var headings []articleHeading
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && len(n.Data) == 2 && n.Data[0] == 'h' && n.Data[1] >= '1' && n.Data[1] <= '6' {
			id := ""
			for _, a := range n.Attr {
				if a.Key == "id" {
					id = a.Val
				}
			}
			var buf bytes.Buffer
			var text func(c *html.Node)
			text = func(c *html.Node) {
				if c.Type == html.TextNode {
					buf.WriteString(c.Data)
				}
				// a footnote marker is not the title: "## Crew[^1]" is "Crew", not "Crew1"
				// (review of 2026-12-14, #13)
				if c.Type == html.ElementNode && c.Data == "sup" {
					return
				}
				for cc := c.FirstChild; cc != nil; cc = cc.NextSibling {
					text(cc)
				}
			}
			text(n)
			if t := strings.TrimSpace(buf.String()); t != "" && id != "" {
				headings = append(headings, articleHeading{Level: int(n.Data[1] - '0'), Text: t, Anchor: strings.TrimPrefix(id, "user-content-")})
			}
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return headings
}

// SubjectHeadings returns, as JSON, the sections of the owner's article in the "subject", for
// the section list of the article editor's internal links (#158, Figma "Section popover"
// 7017:81405): typing "[[Apollo 11/Tom66#" lists them and the link goes to the chosen one
// (subject/Apollo 11/Tom66#crew). The headings are those of the rendered article, with the ids
// it renders. An article the doer cannot read has no sections.
func SubjectHeadings(ctx *context.Context) {
	if !requireSignedInJSON(ctx) {
		return
	}
	subjectName, owner := ctx.FormTrim("subject"), ctx.FormTrim("owner")
	empty := map[string]any{"subject": "", "owner": "", "headings": []articleHeading{}}
	if subjectName == "" || owner == "" {
		ctx.JSON(http.StatusOK, empty)
		return
	}
	subject, err := repo_model.GetSubjectByName(ctx, subjectName)
	if err != nil {
		if repo_model.IsErrSubjectNotExist(err) {
			ctx.JSON(http.StatusOK, empty)
			return
		}
		ctx.ServerError("GetSubjectByName", err)
		return
	}
	repo, content, ok, err := readArticleReadme(ctx, subject, owner)
	if err != nil {
		ctx.ServerError("readArticleReadme", err)
		return
	}
	if !ok {
		ctx.JSON(http.StatusOK, empty)
		return
	}
	rctx := renderhelper.NewRenderContextRepoFile(ctx, repo).WithMarkupType("markdown").WithRelativePath("README.md")
	var out strings.Builder
	if err := markup.Render(rctx, strings.NewReader(content), &out); err != nil {
		ctx.ServerError("Render", err)
		return
	}
	headings := extractHeadings(out.String())
	if headings == nil {
		headings = []articleHeading{}
	}
	// the lookup set the subject, and the permission check loaded the owner (review #29)
	if err := repo.LoadOwner(ctx); err != nil {
		ctx.ServerError("LoadOwner", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"subject": repo.SubjectRelation.Name, "owner": repo.Owner.Name, "headings": headings})
}
