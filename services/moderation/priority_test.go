// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/timeutil"

	"github.com/stretchr/testify/assert"
)

func TestCasePriority(t *testing.T) {
	for name, tc := range map[string]struct {
		reason         moderation_model.Reason
		submissions    int64
		deadlinePassed bool
		want           int
	}{
		"ChildSafety":           {moderation_model.ReasonChildSafety, 1, false, PriorityChildSafety},
		"ChildSafetyBeatsDue":   {moderation_model.ReasonChildSafety, 1, true, PriorityChildSafety},
		"ChildSafetyAllHeld":    {moderation_model.ReasonChildSafety, 0, false, PriorityNormal},
		"DeadlinePassed":        {moderation_model.ReasonNoSource, 1, true, PriorityDeadlinePassed},
		"DeadlinePassedAllHeld": {moderation_model.ReasonNoSource, 0, true, PriorityDeadlinePassed},
		"DeadlineBeatsHarmful":  {moderation_model.ReasonDoxxing, 1, true, PriorityDeadlinePassed},
		"HarmfulOneReport":      {moderation_model.ReasonDoxxing, 1, false, PriorityHigh},
		"HarmfulAllHeld":        {moderation_model.ReasonDoxxing, 0, false, PriorityNormal},
		"ThreeSubmissions":      {moderation_model.ReasonNoSource, 3, false, PriorityHigh},
		"TwoSubmissions":        {moderation_model.ReasonNoSource, 2, false, PriorityNormal},
		"AccuracyOneReport":     {moderation_model.ReasonSomethingElse, 1, false, PriorityNormal},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, casePriority(tc.reason, tc.submissions, tc.deadlinePassed))
		})
	}
}

func TestDeadlinePassed(t *testing.T) {
	const now = timeutil.TimeStamp(1000)
	sources := &moderation_model.Case{Decision: moderation_model.DecisionSourcesRequested}
	for name, tc := range map[string]struct {
		issue *issues_model.Issue
		c     *moderation_model.Case
		want  bool
	}{
		"Passed":        {&issues_model.Issue{DeadlineUnix: 900}, sources, true},
		"DueNow":        {&issues_model.Issue{DeadlineUnix: now}, sources, true},
		"NotYet":        {&issues_model.Issue{DeadlineUnix: 1100}, sources, false},
		"NoDeadline":    {&issues_model.Issue{}, sources, false},
		"Closed":        {&issues_model.Issue{DeadlineUnix: 900, IsClosed: true}, sources, false},
		"OtherDecision": {&issues_model.Issue{DeadlineUnix: 900}, &moderation_model.Case{Decision: moderation_model.DecisionEscalated}, false},
		"NotDecidedYet": {&issues_model.Issue{DeadlineUnix: 900}, &moderation_model.Case{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, deadlinePassed(tc.issue, tc.c, now))
		})
	}
}
