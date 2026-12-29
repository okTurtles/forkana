// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package activities

import (
	"context"
	"slices"

	"code.gitea.io/gitea/models/db"

	"xorm.io/builder"
)

// Moderation rows hold ids of issues and comments in the private cases repository, for
// services/moderation to build what the row says. They are never loaded as the row's Issue or
// Comment, whose title and link the list and the API show, and UpdatedBy is 0: the reader must
// not learn which moderator decided.

// moderationSources are the sources of moderation rows.
var moderationSources = []NotificationSource{NotificationSourceModeration, NotificationSourceModerationOutcome}

// IsModeration reports whether the notification is about a moderation decision.
func (n *Notification) IsModeration() bool {
	return slices.Contains(moderationSources, n.Source)
}

// CreateModerationAlerts tells each user about a decision on a case of an article they own.
func CreateModerationAlerts(ctx context.Context, userIDs []int64, repoID, caseIssueID, commentID int64) error {
	if len(userIDs) == 0 {
		return nil
	}
	rows := make([]*Notification, len(userIDs))
	for i, id := range userIDs {
		rows[i] = &Notification{
			UserID:    id,
			RepoID:    repoID,
			Status:    NotificationStatusUnread,
			Source:    NotificationSourceModeration,
			IssueID:   caseIssueID,
			CommentID: commentID,
		}
	}
	return db.Insert(ctx, rows)
}

// MarkModerationAlertsRead marks the users' unread alerts of a case read, once a newer one
// replaces them. Read rather than deleted, so a user who pinned the row keeps it.
func MarkModerationAlertsRead(ctx context.Context, caseIssueID int64, userIDs []int64) error {
	return markAlertsRead(ctx, caseIssueID, builder.In("user_id", userIDs))
}

// MarkDecisionAlertsRead marks every unread alert about the given decisions of a case read, once
// what they ask for is over.
func MarkDecisionAlertsRead(ctx context.Context, caseIssueID int64, commentIDs []int64) error {
	return markAlertsRead(ctx, caseIssueID, builder.In("comment_id", commentIDs))
}

func markAlertsRead(ctx context.Context, caseIssueID int64, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{
		"issue_id": caseIssueID,
		"status":   NotificationStatusUnread,
		"source":   NotificationSourceModeration,
	}.And(cond)).Cols("status").Update(&Notification{Status: NotificationStatusRead})
	return err
}

// ModerationOutcome is a send of the report form whose reporter is told of an outcome.
type ModerationOutcome struct {
	UserID  int64
	RepoID  int64
	IssueID int64 // the send's first reason issue
}

// SaveModerationOutcomes creates each send's row, or brings the existing one back: a read row
// becomes unread, a pinned one stays pinned, and both move to the top. The caller keeps two
// decisions on one send from running at once.
func SaveModerationOutcomes(ctx context.Context, outcomes []ModerationOutcome) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		for chunk := range slices.Chunk(outcomes, db.DefaultMaxInSize) {
			issueIDs := make([]int64, len(chunk))
			for i, o := range chunk {
				issueIDs[i] = o.IssueID
			}
			sent := builder.Eq{"source": NotificationSourceModerationOutcome}.And(builder.In("issue_id", issueIDs))
			var existing []int64
			if err := db.GetEngine(ctx).Table("notification").Where(sent).Cols("issue_id").Find(&existing); err != nil {
				return err
			}
			if len(existing) > 0 {
				if _, err := db.GetEngine(ctx).Where(sent).And(builder.Neq{"status": NotificationStatusPinned}).
					Cols("status").Update(&Notification{Status: NotificationStatusUnread}); err != nil {
					return err
				}
				if _, err := db.GetEngine(ctx).Where(sent).And(builder.Eq{"status": NotificationStatusPinned}).
					Cols("updated_unix").Update(&Notification{}); err != nil {
					return err
				}
			}
			rows := make([]*Notification, 0, len(chunk))
			for _, o := range chunk {
				if slices.Contains(existing, o.IssueID) {
					continue
				}
				rows = append(rows, &Notification{
					UserID:  o.UserID,
					RepoID:  o.RepoID,
					Status:  NotificationStatusUnread,
					Source:  NotificationSourceModerationOutcome,
					IssueID: o.IssueID,
				})
			}
			if len(rows) > 0 {
				if err := db.Insert(ctx, rows); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// OpenModerationNotification returns the user's moderation row with its article loaded, and
// marks it read unless it is pinned. Another user's row, or one that isn't about moderation, is a
// db.ErrNotExist.
func OpenModerationNotification(ctx context.Context, id, userID int64) (*Notification, error) {
	n, err := GetNotificationByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if n.UserID != userID || !n.IsModeration() {
		return nil, db.ErrNotExist{Resource: "notification", ID: id}
	}
	if err := n.loadRepo(ctx); err != nil {
		return nil, err
	}
	if n.Status == NotificationStatusUnread {
		n.Status = NotificationStatusRead
		if _, err := db.GetEngine(ctx).ID(n.ID).Cols("status").Update(n); err != nil {
			return nil, err
		}
	}
	return n, nil
}
