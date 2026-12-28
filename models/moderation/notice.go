// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"slices"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"

	"xorm.io/builder"
)

// FindLatestDecisions returns each case's latest decision comment that isn't an escalation, by
// case: what its reporters and the owner were last told. Case.Decision can't tell, as Escalate
// replaces it. A case without one isn't in the map.
func FindLatestDecisions(ctx context.Context, caseIssueIDs []int64) (map[int64]*issues_model.Comment, error) {
	latest := make(map[int64]*issues_model.Comment, len(caseIssueIDs))
	for chunk := range slices.Chunk(caseIssueIDs, db.DefaultMaxInSize) {
		comments := make([]*issues_model.Comment, 0, len(chunk))
		if err := db.GetEngine(ctx).
			Where(builder.Eq{"type": issues_model.CommentTypeModerationDecision}.And(builder.In("issue_id", chunk))).
			Asc("id").Find(&comments); err != nil {
			return nil, err
		}
		for _, c := range comments {
			if d := DecisionOf(c); d != nil && d.Decision != DecisionEscalated {
				latest[c.IssueID] = c
			}
		}
	}
	return latest, nil
}

// FindSourceRequests returns the ids of a case's Request sources comments.
func FindSourceRequests(ctx context.Context, caseIssueID int64) ([]int64, error) {
	var comments []*issues_model.Comment
	if err := db.GetEngine(ctx).
		Where(builder.Eq{"type": issues_model.CommentTypeModerationDecision, "issue_id": caseIssueID}).
		Find(&comments); err != nil {
		return nil, err
	}
	var ids []int64
	for _, c := range comments {
		if d := DecisionOf(c); d != nil && d.Decision == DecisionSourcesRequested {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// DecisionOf returns what a decision comment records, or nil for no comment or another one.
func DecisionOf(c *issues_model.Comment) *issues_model.ModerationDecisionMeta {
	if c == nil || c.Type != issues_model.CommentTypeModerationDecision || c.CommentMetaData == nil {
		return nil
	}
	return c.CommentMetaData.ModerationDecision
}

// FirstReportIssueIDs returns the first reason issue of each submission, by submission: the
// issue a reporter's outcome notification points at. It never changes.
func FirstReportIssueIDs(ctx context.Context, submissionIDs []int64) (map[int64]int64, error) {
	firsts := make(map[int64]int64, len(submissionIDs))
	for chunk := range slices.Chunk(submissionIDs, db.DefaultMaxInSize) {
		var rows []struct {
			SubmissionID int64
			FirstID      int64
		}
		if err := db.GetEngine(ctx).Table("moderation_report").
			Select("submission_id, MIN(issue_id) AS first_id").
			In("submission_id", chunk).GroupBy("submission_id").Find(&rows); err != nil {
			return nil, err
		}
		for _, r := range rows {
			firsts[r.SubmissionID] = r.FirstID
		}
	}
	return firsts, nil
}

// FindReportsSentWith returns every report of the submissions that the given reports belong to,
// oldest first.
func FindReportsSentWith(ctx context.Context, reportIssueIDs []int64) ([]*Report, error) {
	reports := make([]*Report, 0, len(reportIssueIDs))
	if len(reportIssueIDs) == 0 {
		return reports, nil
	}
	return reports, db.GetEngine(ctx).
		Where(builder.In("submission_id", builder.Select("submission_id").From("moderation_report").
			Where(builder.In("issue_id", reportIssueIDs)))).
		Asc("issue_id").Find(&reports)
}
