// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"net/http"
	"strconv"

	"code.gitea.io/gitea/routers/common"
	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

// decisionFieldRefusals maps the decision's field errors to their code. They are all 422.
var decisionFieldRefusals = []struct {
	err  error
	code string
}{
	{moderation_service.ErrBadDecision, codeBadDecision},
	{moderation_service.ErrOwnerNoteRequired, codeOwnerNoteRequired},
	{moderation_service.ErrReporterNoteRequired, codeReporterNoteRequired},
	{moderation_service.ErrNoteTooLong, codeNoteTooLong},
	{moderation_service.ErrBadDeadline, codeBadDeadline},
	{moderation_service.ErrBadPassages, codeBadPassages},
	{moderation_service.ErrBadScope, codeBadScope},
	{moderation_service.ErrBadOwnerAction, codeBadOwnerAction},
}

// DecideResponse is the decision's answer: the case, whether the decision closed it, the other
// cases it closed (none until a whole-article removal), and the doer's counts after it.
type DecideResponse struct {
	Case        moderation_service.CaseRef   `json:"case"`
	Closed      bool                         `json:"closed"`
	ClosedCases []moderation_service.CaseRef `json:"closed_cases"`
	Mine        int                          `json:"mine"`
	RoomLeft    int                          `json:"room_left"`
}

// Decide applies a decision to a case (POST /-/moderation/cases/{index}/decide, fields
// decision, owner_note, reporter_note, admin_note; for Request sources, passages (repeated
// submission ids) and deadline (YYYY-MM-DD, empty for the default); for Remove, remove_scope
// (section or article) and owner_action (none, the default, or warn)).
func Decide(ctx *context.Context) {
	in := moderation_service.DecisionInput{
		Decision:     ctx.FormString("decision"),
		OwnerNote:    ctx.FormString("owner_note"),
		ReporterNote: ctx.FormString("reporter_note"),
		AdminNote:    ctx.FormString("admin_note"),
		RemoveScope:  ctx.FormString("remove_scope"),
		OwnerAction:  ctx.FormString("owner_action"),
	}
	// A passage that isn't a number is a malformed request, not a refused decision.
	for _, p := range ctx.Req.Form["passages"] {
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil || id <= 0 {
			ctx.JSONError("passages must be submission ids")
			return
		}
		in.Passages = append(in.Passages, id)
	}
	var deadlineErr error
	if in.Deadline, deadlineErr = common.ParseDeadlineDateToEndOfDay(ctx.FormString("deadline")); deadlineErr != nil {
		// not a date: refused as a deadline out of range would be, after the case's checks
		in.Deadline = moderation_service.InvalidDeadline
	}

	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerError(ctx, "caseIssueByIndex", err, codeBadDecision)
		return
	}
	result, err := moderation_service.ApplyDecision(ctx, ctx.Doer, issue.ID, in)
	if err != nil {
		for _, r := range decisionFieldRefusals {
			if errors.Is(err, r.err) {
				refuse(ctx, http.StatusUnprocessableEntity, r.code)
				return
			}
		}
		answerError(ctx, "ApplyDecision", err, codeBadDecision)
		return
	}
	// Only a whole-article removal closes other cases: an empty list, not null.
	closedCases := result.ClosedCases
	if closedCases == nil {
		closedCases = []moderation_service.CaseRef{}
	}
	ctx.JSON(http.StatusOK, DecideResponse{
		Case:        moderation_service.CaseRef{Index: issue.Index, Link: moderation_service.CaseLink(issue.Index)},
		Closed:      result.Closed,
		ClosedCases: closedCases,
		Mine:        result.Mine,
		RoomLeft:    result.RoomLeft,
	})
}

// ReopenResponse is Reopen's answer: the case.
type ReopenResponse struct {
	Case moderation_service.CaseRef `json:"case"`
}

// Reopen reopens a closed case (POST /-/moderation/cases/{index}/reopen, field reason).
func Reopen(ctx *context.Context) {
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerError(ctx, "caseIssueByIndex", err, codeBadReason)
		return
	}
	if _, err := moderation_service.ReopenCase(ctx, ctx.Doer, issue.ID, ctx.FormString("reason")); err != nil {
		answerError(ctx, "ReopenCase", err, codeBadReason)
		return
	}
	ctx.JSON(http.StatusOK, ReopenResponse{
		Case: moderation_service.CaseRef{Index: issue.Index, Link: moderation_service.CaseLink(issue.Index)},
	})
}
