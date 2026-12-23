// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"net/http"
	"strconv"

	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

// SourcesResponse is the answer of the actions on a case's requested sources: the case.
type SourcesResponse struct {
	Case moderation_service.CaseRef `json:"case"`
}

// MarkSourced marks a flagged passage as sourced, or takes the mark back
// (POST /-/moderation/cases/{index}/sourced, fields passage (a submission id, 0 for the case's
// part) and sourced (true or false)).
func MarkSourced(ctx *context.Context) {
	// Both are required: a missing field must not read as passage 0 or "not sourced".
	passage, err := strconv.ParseInt(ctx.FormString("passage"), 10, 64)
	if err != nil || passage < 0 {
		ctx.JSONError("passage must be a submission id, or 0")
		return
	}
	sourced, err := strconv.ParseBool(ctx.FormString("sourced"))
	if err != nil {
		ctx.JSONError("sourced must be true or false")
		return
	}
	onSources(ctx, "MarkSourced", func(caseIssueID int64) error {
		return moderation_service.MarkSourced(ctx, ctx.Doer, caseIssueID, passage, sourced)
	})
}

// KeepWaiting puts a case back to waiting for the owner's sources
// (POST /-/moderation/cases/{index}/keep-waiting).
func KeepWaiting(ctx *context.Context) {
	onSources(ctx, "KeepWaiting", func(caseIssueID int64) error {
		return moderation_service.KeepWaiting(ctx, ctx.Doer, caseIssueID)
	})
}

func onSources(ctx *context.Context, name string, action func(caseIssueID int64) error) {
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerError(ctx, "caseIssueByIndex", err, "")
		return
	}
	if err := action(issue.ID); err != nil {
		if errors.Is(err, moderation_service.ErrBadPassages) {
			refuse(ctx, http.StatusUnprocessableEntity, codeBadPassages)
			return
		}
		answerError(ctx, name, err, "")
		return
	}
	ctx.JSON(http.StatusOK, SourcesResponse{
		Case: moderation_service.CaseRef{Index: issue.Index, Link: moderation_service.CaseLink(issue.Index)},
	})
}
