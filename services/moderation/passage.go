// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"html/template"

	"code.gitea.io/gitea/models/renderhelper"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/modules/markup/markdown"
)

// renderArticleAt renders an article's README read at a commit, as the article page renders it
// (sanitised), with every block carrying its source range.
func renderArticleAt(ctx context.Context, repo *repo_model.Repository, sha string, raw []byte) (template.HTML, error) {
	rctx := renderhelper.NewRenderContextRepoFile(ctx, repo, renderhelper.RepoFileOptions{
		CurrentRefPath:  "commit/" + sha,
		CurrentTreePath: "",
	}).WithSourceRanges(true)
	html, err := markdown.RenderString(rctx, string(raw))
	if err != nil {
		return "", fmt.Errorf("render case article: %w", err)
	}
	return html, nil
}
