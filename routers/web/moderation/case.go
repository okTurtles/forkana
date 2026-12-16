// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"net/http"

	issues_model "code.gitea.io/gitea/models/issues"
	"code.gitea.io/gitea/modules/util"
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

// ChangePartResponse is Change part's answer: the case the reports are in now (the moved case,
// or the one it was merged into), and whether it was merged.
type ChangePartResponse struct {
	Case   moderation_service.CaseRef `json:"case"`
	Merged bool                       `json:"merged"`
}

// ChangePart moves a case to another part of its article, or merges it into the open case for
// its reason on that part (POST /-/moderation/cases/{index}/part, field section: a part's id
// from the page's Parts).
func ChangePart(ctx *context.Context) {
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		jsonNotFoundOrServerError(ctx, "caseIssueByIndex", err)
		return
	}
	result, err := moderation_service.ChangeCasePart(ctx, ctx.Doer, issue.ID, ctx.FormString("section"))
	if err != nil {
		switch code := refusalCode(err); {
		case code != "":
			refuse(ctx, http.StatusConflict, code)
		case errors.Is(err, util.ErrInvalidArgument):
			refuse(ctx, http.StatusUnprocessableEntity, codeBadSection)
		case errors.Is(err, util.ErrPermissionDenied):
			ctx.JSONErrorNotFound() // no longer a moderator: as RequireModerator answers
		default:
			jsonNotFoundOrServerError(ctx, "ChangeCasePart", err)
		}
		return
	}
	into, err := issues_model.GetIssueByID(ctx, result.Case.IssueID)
	if err != nil {
		ctx.ServerError("GetIssueByID", err)
		return
	}
	ctx.JSON(http.StatusOK, ChangePartResponse{
		Case:   moderation_service.CaseRef{Index: into.Index, Link: moderation_service.CaseLink(into.Index)},
		Merged: result.Merged,
	})
}
