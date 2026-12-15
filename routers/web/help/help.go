// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

// Package help serves Forkana's help pages, under /help.
package help

import (
	"fmt"
	"net/http"

	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/httplib"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/templates"
	"code.gitea.io/gitea/services/context"
)

const (
	tplWhatCanBeReported      templates.TplName = "help/what_can_be_reported"
	tplContributingGuidelines templates.TplName = "help/contributing_guidelines"
)

// navItem is one entry of the Help sidebar (Figma "Help nav" 8159:880). "What can be reported"
// and "Contributing guidelines" exist so far; the other entries link to the pages the design
// plans under /help.
type navItem struct {
	Slug string // its page is /help/<Slug>
	Key  string // help.<Key> is its name
	Icon string
}

type navGroup struct {
	Key   string
	Items []navItem
}

var navGroups = []navGroup{
	{"using_forkana", []navItem{
		{"getting-started", "getting_started", "octicon-book"},
		{"how-to-use-forkana", "how_to_use_forkana", "octicon-question"},
		{"communities", "communities", "octicon-people"},
		{"contact-support", "contact_support", "octicon-mail"},
	}},
	{"guidelines", []navItem{
		{"community-guidelines", "community_guidelines", "octicon-info"},
		{"contributing-guidelines", "contributing_guidelines", "octicon-shield-check"},
		{"what-can-be-reported", "what_can_be_reported", "octicon-report"},
		{"location-restrictions", "location_restrictions", "octicon-circle-slash"},
	}},
}

// reportReason is one reason of the report form, as "What can be reported" explains it.
type reportReason struct {
	Slug string // its anchor: the reason's value in the report form (models/moderation.Reason)
	Key  string // its strings are help.report.<Key>.*
	// Severe reasons have a red label, like their moderation label (child safety).
	Severe     bool
	NotAllowed []string // locale keys of the "Not allowed" examples
	Allowed    []string // locale keys of the "Allowed" examples
	LinkSlug   string   // a help page the reason links to, if any
	LinkKey    string   // the link's text
	Example    bool     // the content warning example (graphic violence)
}

type reasonGroup struct {
	Key     string
	Reasons []reportReason
}

// reason builds a reportReason whose examples are help.report.<key>.not_allowed_1…notAllowed
// and help.report.<key>.allowed_1…allowed.
func reason(slug moderation_model.Reason, key string, notAllowed, allowed int) reportReason {
	r := reportReason{Slug: string(slug), Key: key}
	for i := 1; i <= notAllowed; i++ {
		r.NotAllowed = append(r.NotAllowed, fmt.Sprintf("help.report.%s.not_allowed_%d", key, i))
	}
	for i := 1; i <= allowed; i++ {
		r.Allowed = append(r.Allowed, fmt.Sprintf("help.report.%s.allowed_%d", key, i))
	}
	return r
}

// reasonExamples is how many "Not allowed" and "Allowed" examples each reason has in the locale.
var reasonExamples = map[moderation_model.Reason][2]int{
	moderation_model.ReasonChildSafety:        {3, 2},
	moderation_model.ReasonHateOrHarassment:   {4, 3},
	moderation_model.ReasonDoxxing:            {2, 2},
	moderation_model.ReasonGraphicViolence:    {2, 2},
	moderation_model.ReasonAdultSexualContent: {2, 2},
	moderation_model.ReasonIllegalInRegion:    {1, 1},
	moderation_model.ReasonNoSource:           {2, 2},
	moderation_model.ReasonPlagiarism:         {2, 2},
	moderation_model.ReasonOffTopicOrSpam:     {3, 2},
}

// reasonGroups lists the reasons in the report form's groups and order, taken from the model's
// catalogue (moderation_model.ReportReasons) so the page and the form can't drift apart. Each
// group's heading is help.report.group_<group>. "Something else" has nothing to explain, so the
// page leaves it out, as the design does.
func reasonGroups() []reasonGroup {
	var groups []reasonGroup
	index := map[moderation_model.ReasonGroup]int{}
	for _, info := range moderation_model.ReportReasons() {
		if info.Reason == moderation_model.ReasonSomethingElse {
			continue
		}
		i, ok := index[info.Group]
		if !ok {
			i = len(groups)
			index[info.Group] = i
			groups = append(groups, reasonGroup{Key: "group_" + string(info.Group)})
		}
		counts := reasonExamples[info.Reason]
		r := reason(info.Reason, info.LocaleKey, counts[0], counts[1])
		switch info.Reason {
		case moderation_model.ReasonChildSafety:
			r.Severe = true
		case moderation_model.ReasonGraphicViolence:
			r.Example = true
		case moderation_model.ReasonIllegalInRegion:
			r.LinkSlug, r.LinkKey = "location-restrictions", "help.location_restrictions"
		case moderation_model.ReasonNoSource:
			r.LinkSlug, r.LinkKey = "contributing-guidelines", "help.report.sourcing_rules"
		}
		groups[i].Reasons = append(groups[i].Reasons, r)
	}
	return groups
}

// backLink is where a help page's Back leads: the page that linked to it with
// ?redirect_to=<url> (the report form), if that is a page of this site, or else the home page.
// The page can't use the referrer: Gitea's pages send none (templates/base/head.tmpl).
func backLink(ctx *context.Context) string {
	if redirectTo := ctx.FormString("redirect_to"); redirectTo != "" && httplib.IsCurrentGiteaSiteURL(ctx, redirectTo) {
		return redirectTo
	}
	return setting.AppSubURL + "/"
}

// renderHelpPage renders a help page: Back, the sidebar (help/nav.tmpl) with the page's entry
// marked, and the page's title.
func renderHelpPage(ctx *context.Context, slug, titleKey string, tpl templates.TplName) {
	ctx.Data["BackLink"] = backLink(ctx)
	ctx.Data["Title"] = ctx.Locale.TrString(titleKey)
	ctx.Data["HelpNavGroups"] = navGroups
	ctx.Data["HelpActive"] = slug
	ctx.HTML(http.StatusOK, tpl)
}

// WhatCanBeReported renders the guidance page linked from the report form (#541).
func WhatCanBeReported(ctx *context.Context) {
	ctx.Data["ReasonGroups"] = reasonGroups()
	renderHelpPage(ctx, "what-can-be-reported", "help.what_can_be_reported", tplWhatCanBeReported)
}

// ContributingGuidelines renders Forkana's sourcing rules (#158): evidence-based content is its
// first policy, evidence means primary-source material, and articles making big claims without
// it can be deleted; repeat violations lead to a ban. The article editor's agreement checkbox,
// its contribution tip and "What can be reported" link here.
func ContributingGuidelines(ctx *context.Context) {
	renderHelpPage(ctx, "contributing-guidelines", "help.contributing_guidelines", tplContributingGuidelines)
}
