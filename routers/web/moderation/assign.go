// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"net/http"
	"strconv"

	moderation_model "code.gitea.io/gitea/models/moderation"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/util"
	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

// Refusal codes of the take, assign, unassign, Assign to…, Change part and decision endpoints,
// for the page's copy.
const (
	codeAtLimit         = "at_limit"
	codeNoneLeft        = "none_left"
	codeAlreadyAssigned = "already_assigned"
	codeEscalated       = "escalated"
	codeOwnCase         = "own_case"
	codeClosed          = "closed"
	codeNotYours        = "not_yours"
	codeBadCount        = "bad_count"
	codeCannotAct       = "cannot_act"
	codeBadSection      = "bad_section"
	codeNotModerator    = "not_moderator"
	codeTargetAtLimit   = "target_at_limit"
	codeTargetOwnCase   = "target_own_case"
	codeTargetNotAdmin  = "target_not_admin"
	codeTargetHolds     = "target_holds"
	// a decision's fields (422)
	codeBadDecision          = "bad_decision"
	codeOwnerNoteRequired    = "owner_note_required"
	codeReporterNoteRequired = "reporter_note_required"
	codeNoteTooLong          = "note_too_long"
	codeBadDeadline          = "bad_deadline"
	codeBadPassages          = "bad_passages"
	codeBadScope             = "bad_scope"
	codeBadOwnerAction       = "bad_owner_action"
	// the decision's state refusals (409)
	codeAlreadyRequested = "already_requested"
	codeAlreadyWarned    = "already_warned"
	codeSectionGone      = "section_gone"
	codeStale            = "stale"
	codeTooLarge         = "too_large"
	// the requested sources'
	codeNotRequested   = "not_requested"
	codeDeadlinePassed = "deadline_passed"
	// Reopen's
	codeNotClosed = "not_closed"
	codeMerged    = "merged"
	codeOpenCase  = "open_case_exists"
	codeRemoved   = "article_removed"
	codeBadReason = "bad_reason"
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
	{moderation_service.ErrCannotAct, codeCannotAct},
	{moderation_service.ErrTargetAtLimit, codeTargetAtLimit},
	{moderation_service.ErrTargetOwnCase, codeTargetOwnCase},
	{moderation_service.ErrTargetNotAdmin, codeTargetNotAdmin},
	{moderation_service.ErrTargetHolds, codeTargetHolds},
	{moderation_service.ErrAlreadyRequested, codeAlreadyRequested},
	{moderation_service.ErrAlreadyWarned, codeAlreadyWarned},
	{moderation_service.ErrSectionGone, codeSectionGone},
	{moderation_service.ErrStale, codeStale},
	{moderation_service.ErrArticleTooLarge, codeTooLarge},
	{moderation_service.ErrSourcesNotRequested, codeNotRequested},
	{moderation_service.ErrDeadlinePassed, codeDeadlinePassed},
	{moderation_service.ErrNotClosed, codeNotClosed},
	{moderation_service.ErrMerged, codeMerged},
	{moderation_service.ErrOpenCaseExists, codeOpenCase},
	{moderation_service.ErrArticleRemoved, codeRemoved},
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

// refuse answers in the shape the frontend's fetch helpers render as an error: errorMessage is
// the code's text in the doer's language (moderation.take.<code>), and code lets the page pick
// its own copy instead.
func refuse(ctx *context.Context, status int, code string) {
	var msg string
	// the limits the text names come from the checks, so it can't drift from them
	switch code {
	case codeAtLimit, codeTargetAtLimit:
		msg = ctx.Locale.TrString("moderation.take."+code, setting.Moderation.MaxAssignedCases)
	case codeNoteTooLong:
		msg = ctx.Locale.TrString("moderation.take."+code, moderation_service.MaxNoteLength)
	case codeBadDeadline:
		msg = ctx.Locale.TrString("moderation.take."+code, moderation_service.MaxDeadlineDays)
	case codeBadReason:
		msg = ctx.Locale.TrString("moderation.take."+code, moderation_model.MaxAuditSummaryLength)
	default:
		msg = ctx.Locale.TrString("moderation.take." + code)
	}
	ctx.JSON(status, map[string]any{"errorMessage": msg, "renderFormat": "text", "code": code})
}

// isNotExist reports whether the error is a missing case, issue or cases repository.
func isNotExist(err error) bool {
	return errors.Is(err, util.ErrNotExist)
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

// answerError answers an error of the moderation actions (take, assign, unassign, Assign to…,
// Change part): a refusal is a 409 with its code, a field the service found invalid is a 422
// with invalidCode (none when invalidCode is ""), a missing case is a 404, anything else a
// server error.
func answerError(ctx *context.Context, name string, err error, invalidCode string) {
	if code := refusalCode(err); code != "" {
		refuse(ctx, http.StatusConflict, code)
		return
	}
	// ErrPermissionDenied: the doer stopped being a moderator after RequireModerator let
	// them through. A 404, as RequireModerator answers.
	if isNotExist(err) || errors.Is(err, util.ErrPermissionDenied) {
		ctx.JSONErrorNotFound()
		return
	}
	if errors.Is(err, moderation_service.ErrNotModerator) {
		refuse(ctx, http.StatusUnprocessableEntity, codeNotModerator)
		return
	}
	// no invalidCode: the action has no field the service checks
	if invalidCode != "" && errors.Is(err, util.ErrInvalidArgument) {
		refuse(ctx, http.StatusUnprocessableEntity, invalidCode)
		return
	}
	ctx.ServerError(name, err)
}

func answerAssign(ctx *context.Context, name string, result *moderation_service.AssignResult, err error) {
	if err != nil {
		answerError(ctx, name, err, codeBadCount)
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
		refuse(ctx, http.StatusUnprocessableEntity, codeBadCount)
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

// UserRef is a moderator in the Assign to… answers and the moderator list.
type UserRef struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Avatar string `json:"avatar"`
}

func userRef(ctx *context.Context, u *user_model.User) *UserRef {
	if u == nil {
		return nil
	}
	return &UserRef{ID: u.ID, Name: u.Name, Avatar: u.AvatarLink(ctx)}
}

// AssignToResponse is Assign to…'s answer: who holds the case now and who held it before
// (Undo is Assign to… back to them), and the doer's counts.
type AssignToResponse struct {
	Assignee         *UserRef `json:"assignee"`
	PreviousAssignee *UserRef `json:"previous_assignee"`
	Mine             int      `json:"mine"`
	RoomLeft         int      `json:"room_left"`
}

// AssignTo gives a case to a moderator, or to nobody with assignee 0, whoever holds it now
// (POST /-/moderation/cases/{index}/assign-to, field assignee: a user id).
func AssignTo(ctx *context.Context) {
	// a malformed id is a client's bug, not a choice of moderator: a plain 400
	assigneeID, err := strconv.ParseInt(ctx.FormString("assignee"), 10, 64)
	if err != nil || assigneeID < 0 {
		ctx.JSONError("assignee must be a user id, or 0 for Unassigned")
		return
	}
	issue, _, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		answerError(ctx, "caseIssueByIndex", err, "")
		return
	}
	result, err := moderation_service.AssignTo(ctx, ctx.Doer, issue.ID, assigneeID)
	if err != nil {
		answerError(ctx, "AssignTo", err, "")
		return
	}
	ctx.JSON(http.StatusOK, AssignToResponse{
		Assignee:         userRef(ctx, result.Assignee),
		PreviousAssignee: userRef(ctx, result.Previous),
		Mine:             result.Mine,
		RoomLeft:         result.RoomLeft,
	})
}

// ModeratorEntry is one moderator of the Assign to… picker.
type ModeratorEntry struct {
	UserRef
	Mine    int  `json:"mine"`
	AtLimit bool `json:"at_limit"`
	IsAdmin bool `json:"is_admin"`
}

// Moderators lists the moderators a case can be given to, for the Assign to… picker
// (GET /-/moderation/moderators).
func Moderators(ctx *context.Context) {
	choices, err := moderation_service.ListModerators(ctx)
	if err != nil {
		ctx.ServerError("ListModerators", err)
		return
	}
	out := make([]ModeratorEntry, len(choices))
	for i, m := range choices {
		out[i] = ModeratorEntry{UserRef: *userRef(ctx, m.User), Mine: m.Mine, AtLimit: m.AtLimit, IsAdmin: m.User.IsAdmin}
	}
	ctx.JSON(http.StatusOK, out)
}
