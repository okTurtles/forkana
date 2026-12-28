// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"time"

	activities_model "code.gitea.io/gitea/models/activities"
	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
)

// What an owner's row tells (Notice.Kind).
const (
	NoticeWarning          = "warning" // Notice.Scope says what was removed with it
	NoticeSourcesRequested = "sources_requested"
	NoticeRemoved          = "removed"
	NoticeReversed         = "reversed"
	// NoticeOutcome is a reporter's row: Notice.Reasons.
	NoticeOutcome = "outcome"
)

// Notice is what a moderation row in Notifications says. Its texts are plain text, never
// rendered as Markdown.
//
// An owner's notice must never carry anything about the reporters or the moderator: no names, no
// number of reports, no reporter or admin note, no ids. A reporter's says nothing of other
// reporters, of the note to the owner or of a warning.
type Notice struct {
	Kind string

	// The owner's row. Reason is set on warnings and removals only.
	Part            ArticlePart
	Reason          moderation_model.Reason
	Scope           string             // moderation_model.RemoveSection or RemoveArticle: what was removed
	ReversedScope   string             // what an earlier decision removed and this one doesn't
	ReversedWarning bool               // the reader's earlier warning no longer counts
	DeadlineUnix    timeutil.TimeStamp // the end of the last day
	Note            string             // the moderators' note to the owner

	// The reporter's row. Result is the outcome kind that all the decided reasons share, "" when
	// they differ, or OutcomeInReview when none is decided.
	Reasons []*NoticeReason
	Result  string
}

// NoticeReason is one reason of the reader's own report.
type NoticeReason struct {
	Outcome
	Reason       moderation_model.Reason
	Part         ArticlePart // where the reason's case is now: a moderator can have moved it
	DeadlineUnix timeutil.TimeStamp
	Note         string // the moderators' explanation
}

// LoadNotices returns what the moderation rows of a page of notifications say, by notification
// id. A row whose case or decision is gone has no notice. The number of queries doesn't depend
// on the number of rows.
func LoadNotices(ctx context.Context, nl activities_model.NotificationList) (map[int64]*Notice, error) {
	var alerts, outcomes []*activities_model.Notification
	for _, n := range nl {
		switch n.Source {
		case activities_model.NotificationSourceModeration:
			alerts = append(alerts, n)
		case activities_model.NotificationSourceModerationOutcome:
			outcomes = append(outcomes, n)
		}
	}
	notices := make(map[int64]*Notice, len(alerts)+len(outcomes))
	if err := loadOwnerNotices(ctx, alerts, notices); err != nil {
		return nil, err
	}
	if err := loadReporterNotices(ctx, outcomes, notices); err != nil {
		return nil, err
	}
	return notices, nil
}

func loadOwnerNotices(ctx context.Context, alerts []*activities_model.Notification, notices map[int64]*Notice) error {
	if len(alerts) == 0 {
		return nil
	}
	caseIDs, commentIDs := make([]int64, len(alerts)), make([]int64, len(alerts))
	for i, n := range alerts {
		caseIDs[i], commentIDs[i] = n.IssueID, n.CommentID
	}
	cases, err := moderation_model.GetCasesByIssueIDs(ctx, caseIDs)
	if err != nil {
		return fmt.Errorf("get the alerts' cases: %w", err)
	}
	comments := make(map[int64]*issues_model.Comment, len(commentIDs))
	if err := db.GetEngine(ctx).In("id", commentIDs).Find(&comments); err != nil {
		return fmt.Errorf("get the alerts' decisions: %w", err)
	}
	for _, n := range alerts {
		c, comment := cases[n.IssueID], comments[n.CommentID]
		if d := moderation_model.DecisionOf(comment); c != nil && d != nil && comment.IssueID == c.IssueID {
			notices[n.ID] = ownerNotice(c, d, comment.Content, n.UserID)
		}
	}
	return nil
}

func ownerNotice(c *moderation_model.Case, d *issues_model.ModerationDecisionMeta, note string, readerID int64) *Notice {
	section, title := c.SectionAnchor, c.SectionTitle
	if d.SectionAnchor != nil {
		section, title = *d.SectionAnchor, d.SectionTitle
	}
	n := &Notice{
		Part:            reportedPart(section, title),
		Scope:           d.Scope,
		ReversedScope:   d.ReversedScope,
		ReversedWarning: d.ReversedWarning && readerID == c.TargetUserID,
		Note:            note,
	}
	switch {
	case d.Decision == moderation_model.DecisionSourcesRequested:
		n.Kind, n.DeadlineUnix = NoticeSourcesRequested, decisionDeadline(d)
	case d.Decision != moderation_model.DecisionRemoved:
		n.Kind = NoticeReversed
	case d.OwnerAction == OwnerActionWarn && !d.WarningKept && readerID == c.TargetUserID:
		n.Kind, n.Reason = NoticeWarning, c.Reason
	default:
		// who owns the article now isn't told that its earlier owner was warned, nor is a kept
		// warning given again
		n.Kind, n.Reason = NoticeRemoved, c.Reason
	}
	return n
}

func loadReporterNotices(ctx context.Context, rows []*activities_model.Notification, notices map[int64]*Notice) error {
	if len(rows) == 0 {
		return nil
	}
	issueIDs := make([]int64, len(rows))
	for i, n := range rows {
		issueIDs[i] = n.IssueID
	}
	reports, err := moderation_model.FindReportsSentWith(ctx, issueIDs)
	if err != nil {
		return fmt.Errorf("find the outcomes' reports: %w", err)
	}
	bySubmission := make(map[int64][]*moderation_model.Report, len(rows))
	submissionOf := make(map[int64]int64, len(reports))
	seen := make(map[int64]bool, len(reports))
	caseIDs := make([]int64, 0, len(reports))
	for _, r := range reports {
		bySubmission[r.SubmissionID] = append(bySubmission[r.SubmissionID], r)
		submissionOf[r.IssueID] = r.SubmissionID
		if !seen[r.CaseIssueID] {
			seen[r.CaseIssueID] = true
			caseIDs = append(caseIDs, r.CaseIssueID)
		}
	}
	cases, err := moderation_model.GetCasesByIssueIDs(ctx, caseIDs)
	if err != nil {
		return fmt.Errorf("get the outcomes' cases: %w", err)
	}
	decisions, err := moderation_model.FindLatestDecisions(ctx, caseIDs)
	if err != nil {
		return fmt.Errorf("find the outcomes' decisions: %w", err)
	}
	for _, n := range rows {
		notice := &Notice{Kind: NoticeOutcome}
		mixed := false
		for _, r := range bySubmission[submissionOf[n.IssueID]] {
			c := cases[r.CaseIssueID]
			if c == nil || r.ReporterID != n.UserID {
				continue
			}
			reason := reporterReason(r, c, moderation_model.DecisionOf(decisions[r.CaseIssueID]))
			notice.Reasons = append(notice.Reasons, reason)
			switch {
			case reason.Kind == OutcomeInReview:
			case notice.Result == "":
				notice.Result = reason.Kind
			case notice.Result != reason.Kind:
				mixed = true
			}
		}
		switch {
		case mixed:
			notice.Result = ""
		case notice.Result == "":
			notice.Result = OutcomeInReview
		}
		if len(notice.Reasons) > 0 {
			notices[n.ID] = notice
		}
	}
	return nil
}

func reporterReason(r *moderation_model.Report, c *moderation_model.Case, d *issues_model.ModerationDecisionMeta) *NoticeReason {
	out := &NoticeReason{Outcome: reportOutcome(r, c, d), Reason: r.Reason, Part: reportedPart(c.SectionAnchor, c.SectionTitle)}
	switch out.Kind {
	case OutcomeInReview, OutcomeArticleRemoved:
		return out // no decision of its own
	case OutcomeSourcesRequested:
		out.DeadlineUnix = decisionDeadline(d)
	}
	if d != nil {
		out.Note = d.ReporterNote
	}
	return out
}

// decisionDeadline returns the end of the day a Request sources decision set, 0 when it has none.
func decisionDeadline(d *issues_model.ModerationDecisionMeta) timeutil.TimeStamp {
	day, err := time.ParseInLocation(time.DateOnly, d.Deadline, setting.DefaultUILocation)
	if err != nil {
		return 0
	}
	return timeutil.TimeStamp(endOfDay(day).Unix())
}
