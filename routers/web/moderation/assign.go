// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"net/http"
	"strconv"

	"code.gitea.io/gitea/modules/util"
	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

// Refusal codes of the take, assign and unassign endpoints, for the page's copy.
const (
	codeAtLimit         = "at_limit"
	codeNoneLeft        = "none_left"
	codeAlreadyAssigned = "already_assigned"
	codeEscalated       = "escalated"
	codeOwnCase         = "own_case"
	codeClosed          = "closed"
	codeNotYours        = "not_yours"
	codeBadCount        = "bad_count"
)

// refusals maps the service's errors to their code. They are all 409: the case's or the
// doer's state changed or forbids it.
var refusals = []struct {
	err  error
	code string
}{
	{moderation_service.ErrAtLimit, codeAtLimit},
	{moderation_service.ErrNoneLeft, codeNoneLeft},
	{moderation_service.ErrAlreadyAssigned, codeAlreadyAssigned},
	{moderation_service.ErrEscalated, codeEscalated},
	{moderation_service.ErrOwnCase, codeOwnCase},
	{moderation_service.ErrCaseClosed, codeClosed},
	{moderation_service.ErrNotYours, codeNotYours},
}

// refusalCode returns the code of a refusal, or "" for any other error.
func refusalCode(err error) string {
	for _, r := range refusals {
		if errors.Is(err, r.err) {
			return r.code
		}
	}
	return ""
}

// refuse answers in the shape the frontend's fetch helpers render as an error, with a code.
func refuse(ctx *context.Context, status int, code, msg string) {
	ctx.JSON(status, map[string]any{"errorMessage": msg, "renderFormat": "text", "code": code})
}

// TakenCase is a case the doer was given.
type TakenCase struct {
	Index int64  `json:"index"`
	Link  string `json:"link"`
}

// AssignResponse is the answer of the take, assign and unassign endpoints: the cases taken,
// and the doer's counts after the action.
type AssignResponse struct {
	Taken    []TakenCase `json:"taken"`
	Mine     int         `json:"mine"`
	RoomLeft int         `json:"room_left"`
}

func answerAssign(ctx *context.Context, name string, result *moderation_service.AssignResult, err error) {
	if err != nil {
		if code := refusalCode(err); code != "" {
			refuse(ctx, http.StatusConflict, code, err.Error())
			return
		}
		if errors.Is(err, util.ErrNotExist) {
			ctx.JSONErrorNotFound()
			return
		}
		ctx.ServerError(name, err)
		return
	}
	resp := AssignResponse{Taken: make([]TakenCase, 0, len(result.Taken)), Mine: result.Mine, RoomLeft: result.RoomLeft}
	for _, issue := range result.Taken {
		resp.Taken = append(resp.Taken, TakenCase{Index: issue.Index, Link: moderation_service.CaseLink(issue.Index)})
	}
	ctx.JSON(http.StatusOK, resp)
}

// parseTakeCount reads Take next's count: empty means 1. It must be a positive number; one
// above the room left is clamped by the service. A number too large for an int is still a
// count, clamped the same way.
func parseTakeCount(s string) (int, bool) {
	if s == "" {
		return 1, true
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && n > 0 {
			return n, true // Atoi returns the largest int when the number is out of range
		}
		return 0, false
	}
	return n, n > 0
}

// TakeNext gives the doer the next most urgent cases (POST /-/moderation/take, field count).
func TakeNext(ctx *context.Context) {
	count, ok := parseTakeCount(ctx.FormString("count"))
	if !ok {
		refuse(ctx, http.StatusUnprocessableEntity, codeBadCount, "count must be a positive number")
		return
	}
	result, err := moderation_service.TakeNext(ctx, ctx.Doer, count)
	answerAssign(ctx, "TakeNext", result, err)
}

// AssignToMe assigns a case to the doer (POST /-/moderation/cases/{index}/assign).
func AssignToMe(ctx *context.Context) {
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerAssign(ctx, "AssignToMe", nil, err)
		return
	}
	result, err := moderation_service.AssignToMe(ctx, ctx.Doer, issue.ID)
	answerAssign(ctx, "AssignToMe", result, err)
}

// UnassignMe gives one of the doer's cases back to the queue
// (POST /-/moderation/cases/{index}/unassign).
func UnassignMe(ctx *context.Context) {
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerAssign(ctx, "UnassignMe", nil, err)
		return
	}
	result, err := moderation_service.UnassignMe(ctx, ctx.Doer, issue.ID)
	answerAssign(ctx, "UnassignMe", result, err)
}
