// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation_test

import (
	"testing"

	moderation_model "code.gitea.io/gitea/models/moderation"

	"github.com/stretchr/testify/assert"
)

// The report form lists the reasons in this order, under these two groups (#515).
func TestReportReasons(t *testing.T) {
	want := []moderation_model.ReasonInfo{
		{Reason: moderation_model.ReasonChildSafety, Group: moderation_model.ReasonGroupHarmful, LocaleKey: "child_safety"},
		{Reason: moderation_model.ReasonHateOrHarassment, Group: moderation_model.ReasonGroupHarmful, LocaleKey: "hate_or_harassment"},
		{Reason: moderation_model.ReasonDoxxing, Group: moderation_model.ReasonGroupHarmful, LocaleKey: "doxxing"},
		{Reason: moderation_model.ReasonGraphicViolence, Group: moderation_model.ReasonGroupHarmful, LocaleKey: "graphic_violence"},
		{Reason: moderation_model.ReasonAdultSexualContent, Group: moderation_model.ReasonGroupHarmful, LocaleKey: "adult_sexual_content"},
		{Reason: moderation_model.ReasonIllegalInRegion, Group: moderation_model.ReasonGroupHarmful, LocaleKey: "illegal_in_region"},
		{Reason: moderation_model.ReasonNoSource, Group: moderation_model.ReasonGroupAccuracy, LocaleKey: "no_reliable_source"},
		{Reason: moderation_model.ReasonPlagiarism, Group: moderation_model.ReasonGroupAccuracy, LocaleKey: "plagiarism_or_copyright"},
		{Reason: moderation_model.ReasonOffTopicOrSpam, Group: moderation_model.ReasonGroupAccuracy, LocaleKey: "off_topic_or_spam"},
		{Reason: moderation_model.ReasonSomethingElse, Group: moderation_model.ReasonGroupAccuracy, LocaleKey: "something_else"},
	}
	assert.Equal(t, want, moderation_model.ReportReasons())
	for _, r := range want {
		assert.True(t, r.Reason.IsValid(), r.Reason)
	}
}
