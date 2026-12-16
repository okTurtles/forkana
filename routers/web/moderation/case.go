// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"net/http"

	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

// CaseArticle answers the case's article, rendered, for "Show current article"
// (GET /-/moderation/cases/{index}/article). at=reported renders the revision the case was
// reported on instead of the article now. 404 when the case isn't about an article, or the
// article or that revision is gone.
func CaseArticle(ctx *context.Context) {
	_, c, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		jsonNotFoundOrServerError(ctx, "caseIssueByIndex", err)
		return
	}
	article, err := moderation_service.RenderCaseArticle(ctx, ctx.Doer, c, ctx.FormString("at") == "reported")
	if err != nil {
		jsonNotFoundOrServerError(ctx, "RenderCaseArticle", err)
		return
	}
	ctx.JSON(http.StatusOK, article)
}

// CaseCompare answers "Compare full article": the README's changes from the revision the case
// was reported on to the article now (GET /-/moderation/cases/{index}/compare).
func CaseCompare(ctx *context.Context) {
	_, c, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		jsonNotFoundOrServerError(ctx, "caseIssueByIndex", err)
		return
	}
	compare, err := moderation_service.CompareCaseArticle(ctx, c)
	if err != nil {
		jsonNotFoundOrServerError(ctx, "CompareCaseArticle", err)
		return
	}
	ctx.JSON(http.StatusOK, compare)
}

// jsonNotFoundOrServerError answers a JSON 404 for a missing case, article or revision, and a
// server error otherwise.
func jsonNotFoundOrServerError(ctx *context.Context, name string, err error) {
	if isNotExist(err) {
		ctx.JSONErrorNotFound()
		return
	}
	ctx.ServerError(name, err)
}
