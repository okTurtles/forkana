// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package help

import (
	"fmt"
	"strings"
	"testing"

	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/setting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReasonExampleCounts: the example counts given to reason() match the en-US strings. Too high
// shows a raw key as an example, too low drops one.
func TestReasonExampleCounts(t *testing.T) {
	locale, err := setting.NewConfigProviderFromFile("../../../custom/options/locale/locale_en-US.ini")
	require.NoError(t, err)
	help := locale.Section("help")
	has := func(key string) bool { return help.HasKey(strings.TrimPrefix(key, "help.")) }

	for _, group := range reasonGroups() {
		for _, r := range group.Reasons {
			for _, key := range append(append([]string{}, r.NotAllowed...), r.Allowed...) {
				assert.True(t, has(key), "missing string %s", key)
			}
			assert.False(t, has(fmt.Sprintf("help.report.%s.not_allowed_%d", r.Key, len(r.NotAllowed)+1)), "%s has more Not allowed examples", r.Key)
			assert.False(t, has(fmt.Sprintf("help.report.%s.allowed_%d", r.Key, len(r.Allowed)+1)), "%s has more Allowed examples", r.Key)
		}
	}
}

// TestReasonGroups: the page explains every reason of the report form but "Something else", in
// the form's groups and order, and each has examples.
func TestReasonGroups(t *testing.T) {
	groups := reasonGroups()
	var keys []string
	for _, g := range groups {
		keys = append(keys, g.Key)
	}
	assert.Equal(t, []string{"group_harmful", "group_accuracy"}, keys)

	var got []string
	for _, g := range groups {
		for _, r := range g.Reasons {
			got = append(got, r.Slug)
			assert.NotEmpty(t, r.NotAllowed, "%s has no examples", r.Slug)
		}
	}
	var want []string
	for _, info := range moderation_model.ReportReasons() {
		if info.Reason != moderation_model.ReasonSomethingElse {
			want = append(want, string(info.Reason))
		}
	}
	assert.Equal(t, want, got)
}
