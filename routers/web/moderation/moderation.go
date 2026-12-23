// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

// Package moderation serves the moderation workspace (/-/moderation): the queue (1.5), and the
// case review (1.6).
package moderation

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/templates"
	"code.gitea.io/gitea/modules/util"
	"code.gitea.io/gitea/services/context"
	moderation_service "code.gitea.io/gitea/services/moderation"
)

const (
	tplQueue   templates.TplName = "moderation/queue"
	tplCase    templates.TplName = "moderation/case"
	tplSection templates.TplName = "moderation/section"
)

// RequireEnabled answers 404 while moderation is off, before anything else (signing in
// included) is checked.
func RequireEnabled(ctx *context.Context) {
	if !setting.Moderation.Enabled {
		ctx.NotFound(nil)
	}
}

// RequireModerator lets only moderators through. Other signed-in users get a 404, so the
// workspace's existence isn't revealed to them. Signing in is checked before, by the route's
// reqSignIn.
func RequireModerator(ctx *context.Context) {
	ok, err := moderation_service.IsModerator(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("IsModerator", err)
		return
	}
	if !ok {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["PageIsModeration"] = true
}

// Queue renders the moderation queue: the moderator's workload, the tabs and a page of
// cases. Its markup is the frontend's; ctx.Data["Queue"] is a moderation_service.QueueView.
func Queue(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("moderation.title")
	ctx.Data["ModerationSection"] = "queue"

	opts := parseQueueOptions(func(key string) string { return ctx.FormString(key) })
	view, err := moderation_service.Queue(ctx, ctx.Doer, opts)
	if err != nil {
		ctx.ServerError("Queue", err)
		return
	}
	ctx.Data["Queue"] = view
	ctx.Data["QueueOptions"] = opts // for the queue's tabs and menus: the page doesn't read it yet

	pager := context.NewPagination(int(view.Total), view.PageSize, view.Page, 5)
	pager.AddParamFromRequest(ctx.Req)
	ctx.Data["Page"] = pager
	ctx.HTML(http.StatusOK, tplQueue)
}

// parseQueueOptions reads the queue's query parameters (tab, state, sort, group, assignee, q,
// page). An unknown value means the default; it is never an error.
func parseQueueOptions(form func(string) string) moderation_service.QueueOptions {
	opts := moderation_service.QueueOptions{
		State:    moderation_model.QueueOpen,
		Sort:     moderation_model.QueueSortPriority,
		Keywords: strings.TrimSpace(form("q")),
		Page:     1,
	}
	switch form("tab") {
	case "articles":
		opts.Kind = moderation_model.CaseKindArticle
	case "forks":
		opts.Kind = moderation_model.CaseKindFork
	case "users":
		opts.Kind = moderation_model.CaseKindUser
	}
	switch s := moderation_model.QueueState(form("state")); s {
	case moderation_model.QueueClosed, moderation_model.QueueAll:
		opts.State = s
	}
	switch s := moderation_model.QueueSort(form("sort")); s {
	case moderation_model.QueueSortOldest, moderation_model.QueueSortDeadline:
		opts.Sort = s
	}
	switch a := moderation_model.QueueAssignee(form("assignee")); a {
	case moderation_model.QueueAssignedMe, moderation_model.QueueUnassigned:
		opts.Assignee = a
	}
	opts.Group = form("group") == "article"
	if page, err := strconv.Atoi(form("page")); err == nil && page > 1 {
		opts.Page = page
	}
	return opts
}

// section renders a workspace section that Story 1 shows without content: the
// sidebar with the section current, and its title.
func section(ctx *context.Context, name, titleKey string) {
	ctx.Data["Title"] = ctx.Tr(titleKey)
	ctx.Data["ModerationSection"] = name
	ctx.HTML(http.StatusOK, tplSection)
}

func Messages(ctx *context.Context)   { section(ctx, "messages", "moderation.messages") }
func AuditLog(ctx *context.Context)   { section(ctx, "audit", "moderation.audit_log") }
func Guidelines(ctx *context.Context) { section(ctx, "guidelines", "moderation.guidelines") }
func Settings(ctx *context.Context)   { section(ctx, "settings", "moderation.settings") }

// Case renders one case. It answers 404 for an index that isn't a case of the cases
// repository. ctx.Data["Case"] is a moderation_service.CaseView; its markup is the frontend's.
// Opening the page changes nothing on the case.
func Case(ctx *context.Context) {
	issue, c, err := caseIssueByIndex(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		ctx.NotFoundOrServerError("caseIssueByIndex", isNotExist, err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("moderation.case.title", issue.Index)
	ctx.Data["ModerationSection"] = "queue"

	view, err := moderation_service.BuildCaseView(ctx, ctx.Doer, issue, c)
	if err != nil {
		ctx.ServerError("BuildCaseView", err)
		return
	}
	ctx.Data["Case"] = view
	// for "Returned to the queue after 48 hours"
	ctx.Data["ReturnAfterHours"] = moderation_service.ReturnAfterHours()
	// Request sources' deadline: the default and the most days away (the deadline hint and
	// the decision's check)
	ctx.Data["DeadlineDefaultDays"] = moderation_service.DefaultDeadlineDays
	ctx.Data["DeadlineMaxDays"] = moderation_service.MaxDeadlineDays
	ctx.HTML(http.StatusOK, tplCase)
}

// caseIssueByIndex returns the case issue with the index in the cases repository, and its
// case. A missing cases repository, a missing issue, and an issue that isn't a case (a reason
// issue, a conversation or a pull request) are all NotExist.
func caseIssueByIndex(ctx *context.Context, index int64) (*issues_model.Issue, *moderation_model.Case, error) {
	repo, err := moderation_service.GetCasesRepo(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("get cases repository: %w", err)
	}
	issue, err := issues_model.GetIssueByIndex(ctx, repo.ID, index)
	if err != nil {
		return nil, nil, fmt.Errorf("get case issue #%d: %w", index, err)
	}
	c, err := moderation_model.GetCase(ctx, issue.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("get case %d: %w", issue.ID, err)
	}
	if c == nil || issue.IsPull {
		return nil, nil, util.NewNotExistErrorf("issue %d isn't a case", index)
	}
	return issue, c, nil
}
