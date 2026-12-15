// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"errors"
	"io"
	"net/http"

	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/json"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/markup/markdown"
	"code.gitea.io/gitea/modules/util"
	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

// maxReportBody caps the request body: ten explanations of MaxExplanationLength runes and a
// quote, with room for a JSON encoder that escapes every non-ASCII rune (up to 12 bytes each).
const maxReportBody = 512 << 10

// ReportRequest is the body of POST {article}/-/report.
type ReportRequest struct {
	ClientToken string `json:"client_token"`
	// Anchor is "whole", "section" (Section is a part's id from the report form's data: a
	// heading id or ":intro"), "exact" (Range is the block's data-source-range, as read) or
	// "quote_only" (Quote, and optionally Section, for a block without a range). Every anchor
	// but "whole" needs the CommitSHA the reader saw.
	Anchor    string `json:"anchor"`
	CommitSHA string `json:"commit_sha"`
	Range     string `json:"range"`
	Quote     string `json:"quote"`
	Section   string `json:"section"`
	Reasons   []struct {
		Reason      string `json:"reason"`
		Explanation string `json:"explanation"`
	} `json:"reasons"`
}

// ReportResponse is the answer: Status is "filed", "existing" (the token was already used) or
// "already_reported" (every reason is a repeat; nothing was written). Part is the part of the
// article the report is on, for every status; Opened and Joined split Filed into the reasons
// that opened a case and those that joined one already open, for the confirmation (#517).
type ReportResponse struct {
	Status       string                         `json:"status"`
	SubmissionID int64                          `json:"submission_id,omitempty"`
	Part         moderation_service.ArticlePart `json:"part"`
	Filed        []string                       `json:"filed"`
	Repeated     []string                       `json:"repeated"`
	Opened       []string                       `json:"opened"`
	Joined       []string                       `json:"joined"`
	// Counts are the reader's reports so far, this one included (#540); left out when they
	// couldn't be counted.
	Counts *ReportCounts `json:"counts,omitempty"`
}

// ReportCounts is how many reports (one per reason) the reader has filed, and how many of them
// a moderator upheld.
type ReportCounts struct {
	Filed  int64 `json:"filed"`
	Upheld int64 `json:"upheld"`
}

func reasonStrings(reasons []moderation_model.Reason) []string {
	s := make([]string, len(reasons))
	for i, r := range reasons {
		s[i] = string(r)
	}
	return s
}

// unprocessable answers 422 in the shape the frontend's fetch helpers render as an error.
func unprocessable(ctx *context.Context, msg string) {
	ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"errorMessage": msg, "renderFormat": "text"})
}

// ReportArticle files a report on the article (POST {article}/-/report). The report form
// posts here (custom/templates/shared/repo/report_dialog.tmpl, web_src/js/features/article-report.ts).
func ReportArticle(ctx *context.Context) {
	var req ReportRequest
	body, err := io.ReadAll(io.LimitReader(ctx.Req.Body, maxReportBody+1))
	if err != nil {
		ctx.ServerError("read report", err)
		return
	}
	if len(body) > maxReportBody {
		ctx.JSONError("report too large")
		return
	}
	if err := json.Unmarshal(body, &req); err != nil {
		ctx.JSONError("invalid JSON")
		return
	}

	in := moderation_service.ReportInput{
		Reporter:    ctx.Doer,
		Repo:        ctx.Repo.Repository,
		ClientToken: req.ClientToken,
		Anchor:      moderation_model.AnchorStatus(req.Anchor),
		CommitSHA:   req.CommitSHA,
		Quote:       req.Quote,
		Section:     req.Section,
	}
	if in.Anchor == moderation_model.AnchorExact {
		start, end, ok := markdown.ParseSourceRange(req.Range)
		if !ok {
			unprocessable(ctx, "invalid range")
			return
		}
		in.SourceStart, in.SourceEnd = start, end
	}
	for _, r := range req.Reasons {
		in.Reasons = append(in.Reasons, moderation_service.ReasonInput{
			Reason:      moderation_model.Reason(r.Reason),
			Explanation: r.Explanation,
		})
	}

	result, err := moderation_service.SubmitReport(ctx, in)
	if err != nil {
		if errors.Is(err, util.ErrInvalidArgument) || errors.Is(err, moderation_service.ErrTokenReused) {
			unprocessable(ctx, err.Error())
			return
		}
		ctx.ServerError("SubmitReport", err)
		return
	}

	resp := ReportResponse{
		Part:     result.Part,
		Filed:    reasonStrings(result.Filed),
		Repeated: reasonStrings(result.Repeated),
		Opened:   reasonStrings(result.Opened),
		Joined:   reasonStrings(result.Joined),
	}
	switch {
	case result.Existing:
		resp.Status = "existing"
	case result.Submission == nil:
		resp.Status = "already_reported"
	default:
		resp.Status = "filed"
	}
	if result.Submission != nil {
		resp.SubmissionID = result.Submission.ID
	}
	// the confirmation's "Your reports: …" line; the report is filed whatever happens here
	if filed, upheld, err := moderation_model.CountReportsByReporter(ctx, ctx.Doer.ID); err != nil {
		log.Error("CountReportsByReporter %d: %v", ctx.Doer.ID, err)
	} else {
		resp.Counts = &ReportCounts{Filed: filed, Upheld: upheld}
	}
	ctx.JSON(http.StatusOK, resp)
}

// ReportFormReason is one reason of the report form, with its text in the reader's language.
type ReportFormReason struct {
	Key         string `json:"key"`
	Group       string `json:"group"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// ReportFormResponse is the answer of GET {article}/-/report/form: what the report form needs
// to show its "Which part?" field and its reasons.
type ReportFormResponse struct {
	// CommitSHA is the revision the parts were read from: the report is sent with it.
	CommitSHA string                           `json:"commit_sha"`
	Parts     []moderation_service.ArticlePart `json:"parts"`
	Reasons   []ReportFormReason               `json:"reasons"`
}

// ReportForm answers the report form's data (GET {article}/-/report/form[?commit=<sha>]): the
// article's parts at the commit the reader saw (the default branch head without one) and the
// reasons. The form asks for it when it opens, so viewing an article costs nothing.
func ReportForm(ctx *context.Context) {
	sha, parts, err := moderation_service.ArticleFormParts(ctx, ctx.Repo.Repository, ctx.FormString("commit"))
	if err != nil {
		if errors.Is(err, util.ErrInvalidArgument) {
			unprocessable(ctx, err.Error())
			return
		}
		ctx.ServerError("ArticleFormParts", err)
		return
	}

	infos := moderation_model.ReportReasons()
	reasons := make([]ReportFormReason, len(infos))
	for i, r := range infos {
		reasons[i] = ReportFormReason{
			Key:         string(r.Reason),
			Group:       string(r.Group),
			Name:        ctx.Locale.TrString("help.report." + r.LocaleKey + ".name"),
			Description: ctx.Locale.TrString("help.report." + r.LocaleKey + ".description"),
		}
	}
	ctx.JSON(http.StatusOK, ReportFormResponse{CommitSHA: sha, Parts: parts, Reasons: reasons})
}
