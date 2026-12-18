// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"net/http"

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
// decision, owner_note, reporter_note, admin_note).
func Decide(ctx *context.Context) {
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerError(ctx, "caseIssueByIndex", err, codeBadDecision)
		return
	}
	result, err := moderation_service.ApplyDecision(ctx, ctx.Doer, issue.ID, moderation_service.DecisionInput{
		Decision:     ctx.FormString("decision"),
		OwnerNote:    ctx.FormString("owner_note"),
		ReporterNote: ctx.FormString("reporter_note"),
		AdminNote:    ctx.FormString("admin_note"),
	})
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
	// Only a whole-article removal (sprint 6) closes other cases: an empty list, not null.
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
