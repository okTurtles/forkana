// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"

	"code.gitea.io/gitea/models/db"
	"code.gitea.io/gitea/modules/timeutil"

	"xorm.io/builder"
)

// ActorRole is the role an audited action was taken in, at the time it was taken.
type ActorRole string

const (
	ActorUser      ActorRole = "user"      // a reader filing a report
	ActorModerator ActorRole = "moderator" // a member of the moderators team
	ActorAdmin     ActorRole = "admin"     // a site administrator, whether or not also in the team
	ActorAutomatic ActorRole = "automatic" // Forkana itself; ActorID is 0
)

// AuditAction is an entry of the audit catalogue (foundations decisions 6). Later stories
// append actions; existing ones are never renamed.
type AuditAction string

const (
	AuditReportFiled AuditAction = "report_filed"
	// AuditAssigned: a moderator gave the case to another (Assign to…). Summary: to:<user id>,
	// then " from:<user id>" when someone held it.
	AuditAssigned AuditAction = "assigned"
	// AuditTaken: the actor took the case. Summary: "", or from:<user id> when they took it
	// from another moderator (Assign to… themselves).
	AuditTaken AuditAction = "taken"
	// AuditReturnedToQueue: the case went back to the queue. Summary: AuditSummaryReleased (its
	// holder gave it back), AuditSummaryTimeout (the 48-hour return), or from:<user id> (another
	// moderator took it off its holder).
	AuditReturnedToQueue AuditAction = "returned_to_queue"
	// AuditReturnedToModerator: a waiting case came back to its moderator. Summary is the
	// attention (needs_reply and source_added: actor user, for source_added whoever pushed the
	// change; deadline_passed: automatic; admin_decided: admin).
	AuditReturnedToModerator AuditAction = "returned_to_moderator"
	AuditDecided             AuditAction = "decided"
	AuditWarned              AuditAction = "warned"
	AuditReopened            AuditAction = "reopened"
	AuditEscalated           AuditAction = "escalated"
	// AuditPartChanged: Change part moved the case to another part. Summary: from:<section>.
	AuditPartChanged AuditAction = "part_changed"
	// AuditMerged: Change part merged the case into the open case with the same key, which
	// takes its reports. Summary: into:<case issue id>. Written on the merged case.
	AuditMerged AuditAction = "merged"
	// AuditClosedWithArticle: another case removed the whole article, so this one closed.
	// Summary: by:<case issue id>.
	AuditClosedWithArticle AuditAction = "closed_with_article"
	// AuditOverturned: a new decision on the reopened case reversed its earlier removal: the
	// case's active sanctions were overturned, and a moderation tombstone lifted. Summary:
	// to:<the new decision>.
	AuditOverturned AuditAction = "overturned"
	// AuditClaimSourced: the moderator marked a flagged passage as sourced, or took the mark
	// back. Summary: sourced:<submission id> or unsourced:<submission id> (0: the case's part).
	AuditClaimSourced AuditAction = "claim_sourced"
	// AuditKeptWaiting: the moderator put a case whose sources were requested back to waiting
	// for its owner, until the same deadline.
	AuditKeptWaiting AuditAction = "kept_waiting"
)

// Summaries of AuditReturnedToQueue.
const (
	AuditSummaryReleased = "released"
	AuditSummaryTimeout  = "timeout"
)

// MaxAuditSummaryLength caps Summary, in characters, such as a reopen reason.
const MaxAuditSummaryLength = 255

// Audit is one entry of the moderation audit log. It is append-only: this package inserts and
// reads entries, and has nothing to change or delete one. Entries are written by
// services/moderation in the same transaction as the action they record. Summary is made by
// the service from a fixed template. The one exception is a reopen, whose Summary is the
// reopening moderator's reason (at most MaxAuditSummaryLength). Never text from a reporter
// or an owner, an IP or an email address.
type Audit struct {
	ID                  int64              `xorm:"pk autoincr"`
	CreatedUnix         timeutil.TimeStamp `xorm:"INDEX created"`
	ActorID             int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	ActorRole           ActorRole          `xorm:"VARCHAR(16) NOT NULL"`
	Action              AuditAction        `xorm:"VARCHAR(32) INDEX NOT NULL"`
	CaseIssueID         int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	ConversationIssueID int64              `xorm:"NOT NULL DEFAULT 0"`
	TargetUserID        int64              `xorm:"INDEX NOT NULL DEFAULT 0"`
	TargetRepoID        int64              `xorm:"NOT NULL DEFAULT 0"`
	Reason              Reason             `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	Summary             string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	CommentID           int64              `xorm:"NOT NULL DEFAULT 0"`
}

func (*Audit) TableName() string { return "moderation_audit" }

// InsertAudit appends an entry to the audit log.
func InsertAudit(ctx context.Context, a *Audit) error {
	return db.Insert(ctx, a)
}

// FindAuditByCase returns a case's audit entries, oldest first.
func FindAuditByCase(ctx context.Context, caseIssueID int64) ([]*Audit, error) {
	entries := make([]*Audit, 0, 4)
	return entries, db.GetEngine(ctx).Where(builder.Eq{"case_issue_id": caseIssueID}).Asc("id").Find(&entries)
}

// HasAuditSince reports whether the case has an entry with the action and the summary, written
// at or after since.
func HasAuditSince(ctx context.Context, caseIssueID int64, action AuditAction, summary string, since timeutil.TimeStamp) (bool, error) {
	return db.GetEngine(ctx).
		Where(builder.Eq{"case_issue_id": caseIssueID, "action": action, "summary": summary}.
			And(builder.Gte{"created_unix": since})).
		Exist(new(Audit))
}
