// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"testing"

	moderation_model "code.gitea.io/gitea/models/moderation"
	moderation_service "code.gitea.io/gitea/services/moderation"

	"github.com/stretchr/testify/assert"
)

func TestParseQueueOptions(t *testing.T) {
	defaults := moderation_service.QueueOptions{
		State: moderation_model.QueueOpen,
		Sort:  moderation_model.QueueSortPriority,
		Page:  1,
	}
	for name, tc := range map[string]struct {
		form map[string]string
		want moderation_service.QueueOptions
	}{
		"Defaults": {nil, defaults},
		"Everything": {
			map[string]string{"tab": "forks", "state": "closed", "sort": "deadline", "group": "article", "assignee": "me", "q": "  early life ", "page": "3"},
			moderation_service.QueueOptions{
				Kind: moderation_model.CaseKindFork, State: moderation_model.QueueClosed, Sort: moderation_model.QueueSortDeadline,
				Group: true, Assignee: moderation_model.QueueAssignedMe, Keywords: "early life", Page: 3,
			},
		},
		"Articles":    {map[string]string{"tab": "articles", "state": "all", "sort": "oldest", "assignee": "none"}, moderation_service.QueueOptions{Kind: moderation_model.CaseKindArticle, State: moderation_model.QueueAll, Sort: moderation_model.QueueSortOldest, Assignee: moderation_model.QueueUnassigned, Page: 1}},
		"Users":       {map[string]string{"tab": "users"}, moderation_service.QueueOptions{Kind: moderation_model.CaseKindUser, State: moderation_model.QueueOpen, Sort: moderation_model.QueueSortPriority, Page: 1}},
		"UnknownAll":  {map[string]string{"tab": "subjects", "state": "pending", "sort": "random", "group": "owner", "assignee": "someone", "page": "-2"}, defaults},
		"BadPage":     {map[string]string{"page": "two"}, defaults},
		"ExplicitAll": {map[string]string{"tab": "all", "group": "none"}, defaults},
	} {
		t.Run(name, func(t *testing.T) {
			got := parseQueueOptions(func(key string) string { return tc.form[key] })
			assert.Equal(t, tc.want, got)
		})
	}
}
