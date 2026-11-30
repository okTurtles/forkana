// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

// Package moderation serves the moderation workspace (/-/moderation). Its pages are
// placeholders until the queue (1.5) and the case review (1.6) land.
package moderation

import (
	"net/http"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	repo_model "code.gitea.io/gitea/models/repo"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/templates"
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

// Queue renders the moderation queue (placeholder).
func Queue(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("moderation.title")
	ctx.Data["ModerationSection"] = "queue"
	ctx.HTML(http.StatusOK, tplQueue)
}

// section renders a workspace section that Story 1 shows without content (#538): the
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

// Case renders one case (placeholder). It answers 404 for an index that isn't a case of the
// cases repository.
func Case(ctx *context.Context) {
	repo, err := moderation_service.GetCasesRepo(ctx)
	if err != nil {
		ctx.NotFoundOrServerError("GetCasesRepo", repo_model.IsErrRepoNotExist, err)
		return
	}
	issue, err := issues_model.GetIssueByIndex(ctx, repo.ID, ctx.PathParamInt64("index"))
	if err != nil {
		ctx.NotFoundOrServerError("GetIssueByIndex", issues_model.IsErrIssueNotExist, err)
		return
	}
	c, err := moderation_model.GetCase(ctx, issue.ID)
	if err != nil {
		ctx.ServerError("GetCase", err)
		return
	}
	if c == nil || issue.IsPull { // a reason issue, a conversation or a pull request
		ctx.NotFound(nil)
		return
	}
	ctx.Data["Title"] = ctx.Tr("moderation.case.title", issue.Index)
	ctx.Data["CaseIndex"] = issue.Index
	ctx.Data["ModerationSection"] = "queue"

	// Placeholder for the case review (1.6): the reported passage, highlighted.
	passage, err := moderation_service.RenderCasePassage(ctx, c)
	if err != nil {
		ctx.ServerError("RenderCasePassage", err)
		return
	}
	ctx.Data["Passage"] = passage
	ctx.HTML(http.StatusOK, tplCase)
}
