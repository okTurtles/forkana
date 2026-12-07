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
	"code.gitea.io/gitea/modules/gitrepo"
	"code.gitea.io/gitea/modules/markup"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/services/context"

	"golang.org/x/net/html"
)

// articleSourcesLimit bounds the articles whose sources SubjectArticles counts: each one is a
// README read from git. The subject search shows the first three.
const articleSourcesLimit = 10

// readArticleReadme returns the README of the owner's article in the subject, if the doer may
// read it; ok is false when there is no such article to show.
func readArticleReadme(ctx *context.Context, subjectName, owner string) (repo *repo_model.Repository, content string, ok bool, err error) {
	repo, err = repo_model.GetRepositoryByOwnerAndSubject(ctx, owner, subjectName)
	if err != nil {
		if repo_model.IsErrRepoNotExist(err) || repo_model.IsErrSubjectNotExist(err) {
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
	commit, err := gitRepo.GetBranchCommit(repo.DefaultBranch)
	if err != nil {
		return nil, "", false, nil //nolint:nilerr // an article without a readable branch has nothing to show
	}
	content, err = commit.GetFileContent("README.md", int(setting.UI.MaxDisplayFileSize))
	if err != nil {
		return nil, "", false, nil //nolint:nilerr // an article without a README has nothing to show
	}
	return repo, content, true, nil
}

var (
	footnoteDefinitionRe = regexp.MustCompile(`(?m)^ {0,3}\[\^([^\]\s]+)\]:`)
	footnoteReferenceRe  = regexp.MustCompile(`\[\^([^\]\s]+)\]`)
	fenceRe              = regexp.MustCompile("(?m)^ {0,3}(```|~~~)")
)

// countCitedSources counts the sources an article cites: its footnote definitions that the
// text refers to, as its References list shows them (issue #399). Fenced code is left out.
func countCitedSources(content string) int {
	// drop fenced code: every other fence line starts or ends a block
	var text strings.Builder
	inCode := false
	for line := range strings.SplitSeq(content, "\n") {
		if fenceRe.MatchString(line) {
			inCode = !inCode
			continue
		}
		if !inCode {
			text.WriteString(line)
			text.WriteByte('\n')
		}
	}
	body := text.String()
	defined := map[string]bool{}
	for _, m := range footnoteDefinitionRe.FindAllStringSubmatch(body, -1) {
		defined[m[1]] = true
	}
	withoutDefinitions := footnoteDefinitionRe.ReplaceAllString(body, "")
	cited := map[string]bool{}
	for _, m := range footnoteReferenceRe.FindAllStringSubmatch(withoutDefinitions, -1) {
		if defined[m[1]] {
			cited[m[1]] = true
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
	subjectName, owner := ctx.FormTrim("subject"), ctx.FormTrim("owner")
	empty := map[string]any{"subject": "", "owner": "", "headings": []articleHeading{}}
	if subjectName == "" || owner == "" {
		ctx.JSON(http.StatusOK, empty)
		return
	}
	repo, content, ok, err := readArticleReadme(ctx, subjectName, owner)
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
	if err := repo.LoadOwner(ctx); err != nil {
		ctx.ServerError("LoadOwner", err)
		return
	}
	subject := subjectName
	if s, err := repo_model.GetSubjectByName(ctx, subjectName); err == nil {
		subject = s.Name
	}
	ctx.JSON(http.StatusOK, map[string]any{"subject": subject, "owner": repo.Owner.Name, "headings": headings})
}
