// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

// Package moderation holds the data of Forkana's moderation: the cases repository it lives in,
// the labels its issues carry and its own tables.
package moderation

// CoreLabel is one of the org labels the moderation issues carry. A label whose scope is
// exclusive uses Gitea's scoped-label behaviour: an issue carries at most one value of it.
//
// They are defined here rather than as a template in options/label, because a template there
// would show up in every repository's label template picker.
type CoreLabel struct {
	Name        string
	Exclusive   bool
	Color       string
	Description string
}

// Label names used by the moderation services. Each one is in CoreLabels.
const (
	LabelTypeCase         = "type/case"
	LabelTypeReport       = "type/report"
	LabelTypeConversation = "type/conversation"

	LabelKindArticle = "kind/article"
	LabelKindFork    = "kind/fork"
	LabelKindUser    = "kind/user"
	LabelKindSubject = "kind/subject"

	LabelSourceReader  = "source/reader"
	LabelSourceForkana = "source/forkana"

	LabelDecisionDismissed        = "decision/dismissed"
	LabelDecisionResolved         = "decision/resolved"
	LabelDecisionSourcesRequested = "decision/sources-requested"
	LabelDecisionRemoved          = "decision/removed"
	LabelDecisionEscalated        = "decision/escalated"

	LabelResolutionSourcesAdded         = "resolution/sources-added"
	LabelResolutionRemovedAfterDeadline = "resolution/removed-after-deadline"
	LabelResolutionOverturned           = "resolution/overturned"
	LabelResolutionMerged               = "resolution/merged"
	LabelResolutionArticleRemoved       = "resolution/article-removed"

	LabelStatusNeedsAdmin = "status/needs-admin"

	LabelOutcomeUpheld    = "outcome/upheld"
	LabelOutcomeDismissed = "outcome/dismissed"

	// ReasonLabelPrefix starts the name of every reason label: ReasonLabelPrefix + Reason.
	ReasonLabelPrefix = "reason/"
)

// Reason is one of the reasons a reader can report an article for.
type Reason string

// The report reasons, in the order the report form lists them.
const (
	ReasonChildSafety        Reason = "child-safety"
	ReasonHateOrHarassment   Reason = "hate-or-harassment"
	ReasonDoxxing            Reason = "doxxing"
	ReasonGraphicViolence    Reason = "graphic-violence"
	ReasonAdultSexualContent Reason = "adult-sexual-content"
	ReasonIllegalInRegion    Reason = "illegal-in-region"
	ReasonNoSource           Reason = "no-source"
	ReasonPlagiarism         Reason = "plagiarism-or-copyright"
	ReasonOffTopicOrSpam     Reason = "off-topic-or-spam"
	ReasonSomethingElse      Reason = "something-else"
)

// ReasonGroup is the heading a reason is listed under in the report form and on "What can be
// reported": help.report.group_<ReasonGroup>.
type ReasonGroup string

const (
	ReasonGroupHarmful  ReasonGroup = "harmful"  // "Harmful or unsafe"
	ReasonGroupAccuracy ReasonGroup = "accuracy" // "Accuracy and quality"
)

// ReasonInfo is what the report form needs of a reason: its group, and the key of its name and
// description in the locale (help.report.<LocaleKey>.name and .description).
type ReasonInfo struct {
	Reason    Reason
	Group     ReasonGroup
	LocaleKey string
}

// reasonDescriptions holds every reason, in form order, with its form group, its locale key and
// the description of its label. The report form takes its text from the locale, not from here.
var reasonDescriptions = []struct {
	ReasonInfo
	Description string
}{
	{ReasonInfo{ReasonChildSafety, ReasonGroupHarmful, "child_safety"}, "Sexualises, exploits or endangers minors. Reviewed first."},
	{ReasonInfo{ReasonHateOrHarassment, ReasonGroupHarmful, "hate_or_harassment"}, "Attacks people for who they are, or targets a specific person."},
	{ReasonInfo{ReasonDoxxing, ReasonGroupHarmful, "doxxing"}, "Shares someone's private details, like a home address or phone number."},
	{ReasonInfo{ReasonGraphicViolence, ReasonGroupHarmful, "graphic_violence"}, "Shows real gore or violence."},
	{ReasonInfo{ReasonAdultSexualContent, ReasonGroupHarmful, "adult_sexual_content"}, "Sexually explicit text or images."},
	{ReasonInfo{ReasonIllegalInRegion, ReasonGroupHarmful, "illegal_in_region"}, "Breaks the law where you live. It may be hidden only there."},
	// The reason's locale key is still no_reliable_source; its name there is "No source".
	{ReasonInfo{ReasonNoSource, ReasonGroupAccuracy, "no_reliable_source"}, "A factual claim nobody else could go and check."},
	{ReasonInfo{ReasonPlagiarism, ReasonGroupAccuracy, "plagiarism_or_copyright"}, "Copied from somewhere else without credit or permission."},
	{ReasonInfo{ReasonOffTopicOrSpam, ReasonGroupAccuracy, "off_topic_or_spam"}, "Unrelated to the subject, advertising, or repeated content."},
	{ReasonInfo{ReasonSomethingElse, ReasonGroupAccuracy, "something_else"}, "Anything not listed above."},
}

// ReportReasons returns every report reason in the order the report form lists them.
func ReportReasons() []ReasonInfo {
	infos := make([]ReasonInfo, len(reasonDescriptions))
	for i, d := range reasonDescriptions {
		infos[i] = d.ReasonInfo
	}
	return infos
}

// IsValid reports whether r is one of the report reasons: every reason has a group.
func (r Reason) IsValid() bool { return r.Group() != "" }

// info returns the reason's entry of the reason table, or the zero entry for a value that isn't
// a report reason.
func (r Reason) info() ReasonInfo {
	for _, d := range reasonDescriptions {
		if d.Reason == r {
			return d.ReasonInfo
		}
	}
	return ReasonInfo{}
}

// Group returns the reason's form group, or "" for a value that isn't a report reason.
func (r Reason) Group() ReasonGroup {
	return r.info().Group
}

// LocaleKey returns the key of the reason's name and description in the locale
// (help.report.<key>.name), or "" for a value that isn't a report reason. The queue and the case
// page name a reason with it (#543).
func (r Reason) LocaleKey() string {
	return r.info().LocaleKey
}

// LabelName returns the name of the reason's label.
func (r Reason) LabelName() string {
	return ReasonLabelPrefix + string(r)
}

const (
	colorRed     = "#d73a4a"
	colorNeutral = "#6e7781"
	colorBlue    = "#0969da"
	colorPurple  = "#8250df"
	colorGreen   = "#1a7f37"
	colorOrange  = "#bc4c00"
	colorYellow  = "#9a6700"
)

// CoreLabels returns the org labels moderation setup creates. The flag/* labels are left to
// the automatic flags that set them (Story 2).
func CoreLabels() []CoreLabel {
	labels := []CoreLabel{
		{LabelTypeCase, true, colorBlue, "All the reports for one reason on one part of a target, and the moderator's decision"},
		{LabelTypeReport, true, colorBlue, "One reason a reader ticked in one report"},
		{LabelTypeConversation, true, colorBlue, "Messages between moderators and one participant of a case"},

		{LabelKindArticle, true, colorPurple, "The case is about an article"},
		{LabelKindFork, true, colorPurple, "The case is about a fork of an article"},
		{LabelKindUser, true, colorPurple, "The case is about a user"},
		{LabelKindSubject, true, colorPurple, "The case is about a subject"},
	}
	for _, r := range reasonDescriptions {
		color := colorNeutral
		if r.Reason == ReasonChildSafety {
			color = colorRed
		}
		// Exclusive: a case and a report each have exactly one reason.
		labels = append(labels, CoreLabel{r.Reason.LabelName(), true, color, r.Description})
	}
	return append(labels,
		CoreLabel{LabelSourceReader, false, colorNeutral, "Reported by a reader"},
		CoreLabel{LabelSourceForkana, false, colorNeutral, "Flagged by Forkana"},

		CoreLabel{LabelDecisionDismissed, true, colorGreen, "No violation: the article stays as it is"},
		CoreLabel{LabelDecisionResolved, true, colorGreen, "The owner fixed it: nothing goes on their record"},
		CoreLabel{LabelDecisionSourcesRequested, true, colorYellow, "The owner was asked to add sources before a deadline"},
		CoreLabel{LabelDecisionRemoved, true, colorRed, "The section, or the whole article, was removed"},
		CoreLabel{LabelDecisionEscalated, true, colorOrange, "Sent to a site administrator"},

		CoreLabel{LabelResolutionSourcesAdded, true, colorGreen, "The owner added the requested sources"},
		CoreLabel{LabelResolutionRemovedAfterDeadline, true, colorRed, "Removed by a moderator after the sources deadline passed"},
		CoreLabel{LabelResolutionOverturned, true, colorOrange, "The decision was overturned"},
		CoreLabel{LabelResolutionMerged, true, colorNeutral, "Merged into the open case for the same reason on the same part"},
		CoreLabel{LabelResolutionArticleRemoved, true, colorRed, "Closed because another case removed the whole article"},

		CoreLabel{LabelStatusNeedsAdmin, false, colorOrange, "Waiting for a site administrator"},

		CoreLabel{LabelOutcomeUpheld, true, colorRed, "The moderator upheld this reason"},
		CoreLabel{LabelOutcomeDismissed, true, colorGreen, "The moderator dismissed this reason"},
	)
}
