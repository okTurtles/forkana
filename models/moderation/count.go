// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"

	"code.gitea.io/gitea/models/db"
	repo_model "code.gitea.io/gitea/models/repo"

	"xorm.io/builder"
)

// caseIssueIDsCond selects the issues with the moderation org's type/case label: the cases, as
// opposed to the reason issues of the same repository.
func caseIssueIDsCond() *builder.Builder {
	return builder.Select("issue_label.issue_id").From("issue_label").
		InnerJoin("label", "label.id = issue_label.label_id").
		Where(builder.Eq{"label.name": LabelTypeCase}.And(builder.In("label.org_id", repo_model.ModerationOrgIDCond())))
}

// CountOpenAssignedCases counts the open cases (type/case issues of the cases repository)
// assigned to the user: the badge beside the account menu's Moderation entry. It is one query,
// because the account menu is on every page. Subqueries rather than joins, so that an issue
// is counted once whatever its labels and assignees. A case waiting on its owner after Request
// sources still counts (foundations decisions 12).
func CountOpenAssignedCases(ctx context.Context, userID int64) (int64, error) {
	if userID <= 0 {
		return 0, nil
	}
	return db.GetEngine(ctx).Table("issue").
		Where(builder.Eq{"issue.is_closed": false, "issue.is_pull": false}).
		And(builder.In("issue.repo_id", repo_model.ModerationCasesRepoIDCond())).
		And(builder.In("issue.id", builder.Select("issue_id").From("issue_assignees").
			Where(builder.Eq{"assignee_id": userID}))).
		And(builder.In("issue.id", caseIssueIDsCond())).
		Count()
}

// CountOpenAssignedCasesByUsers is CountOpenAssignedCases for several users in one query: the
// Assign to… picker's counts. A user with no open case isn't in the map.
func CountOpenAssignedCasesByUsers(ctx context.Context, userIDs []int64) (map[int64]int64, error) {
	counts := make(map[int64]int64, len(userIDs))
	if len(userIDs) == 0 {
		return counts, nil
	}
	var rows []struct {
		AssigneeID int64
		N          int64
	}
	if err := db.GetEngine(ctx).Table("issue_assignees").
		Select("issue_assignees.assignee_id, COUNT(*) AS n").
		Join("INNER", "issue", "issue.id = issue_assignees.issue_id").
		Where(builder.In("issue_assignees.assignee_id", userIDs)).
		And(builder.Eq{"issue.is_closed": false, "issue.is_pull": false}).
		And(builder.In("issue.repo_id", repo_model.ModerationCasesRepoIDCond())).
		And(builder.In("issue.id", caseIssueIDsCond())).
		GroupBy("issue_assignees.assignee_id").
		Find(&rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		counts[r.AssigneeID] = r.N
	}
	return counts, nil
}
