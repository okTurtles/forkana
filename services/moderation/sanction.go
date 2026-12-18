// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"
	"time"

	"code.gitea.io/gitea/models/db"
	moderation_model "code.gitea.io/gitea/models/moderation"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/globallock"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// WarningMonths is how long a warning stays in force, in calendar months.
const WarningMonths = 12

// WarningOptions is a warning given from a case.
type WarningOptions struct {
	Doer        *user_model.User
	CaseIssueID int64
	// ConversationIssueID is the conversation the warning message went to; 0 until
	// conversations land (1.9).
	ConversationIssueID int64
}

// ErrAlreadyWarned refuses a second warning in force from the same case. It is an AlreadyExist
// error; the decision handler answers it with a 409.
var ErrAlreadyWarned = util.NewAlreadyExistErrorf("the case already gave a warning in force")

// IssueWarning warns the owner of a case's target: a warning sanction in force for
// WarningMonths calendar months, and its "warned" audit entry, in one transaction
// (foundations decisions 6–7). A warning only records: it never changes the user.
// It refuses doers who aren't moderators, merged cases, and a second warning in force from the
// same case (ErrAlreadyWarned). A Remove decision with Warn calls issueWarningInTx instead,
// under the case's lock.
func IssueWarning(ctx context.Context, opts WarningOptions) (*moderation_model.Sanction, error) {
	isModerator, err := IsModerator(ctx, opts.Doer)
	if err != nil {
		return nil, fmt.Errorf("check moderator: %w", err)
	}
	if !isModerator {
		return nil, util.NewPermissionDeniedErrorf("only moderators can warn")
	}
	c, err := moderation_model.GetCase(ctx, opts.CaseIssueID)
	if err != nil {
		return nil, fmt.Errorf("get case %d: %w", opts.CaseIssueID, err)
	}
	if c == nil {
		return nil, util.NewNotExistErrorf("case %d has no user to warn", opts.CaseIssueID)
	}

	// Two moderators warning from one case at once: one warning.
	release, err := globallock.Lock(ctx, fmt.Sprintf("moderation:sanction:case:%d", c.IssueID))
	if err != nil {
		return nil, fmt.Errorf("lock the case's sanctions: %w", err)
	}
	defer release()

	var sanction *moderation_model.Sanction
	err = db.WithTx(ctx, func(ctx context.Context) error {
		sanction, err = issueWarningInTx(ctx, opts.Doer, c, opts.ConversationIssueID, time.Now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return sanction, nil
}

// issueWarningInTx gives the warning and writes its "warned" audit entry. The caller runs it in
// a transaction and holds a lock that keeps a second warning from the case out: IssueWarning's
// sanction lock, or the case's lock for a decision.
func issueWarningInTx(ctx context.Context, doer *user_model.User, c *moderation_model.Case, conversationIssueID int64, now time.Time) (*moderation_model.Sanction, error) {
	if c.TargetUserID == 0 {
		return nil, util.NewNotExistErrorf("case %d has no user to warn", c.IssueID)
	}
	// A merged case's reports are in the case it was merged into, which warns instead: one
	// offence, one warning. Whether a closed case can still warn is the decision service's
	// rule (1.6).
	if c.MergedIntoIssueID != 0 {
		return nil, util.NewInvalidArgumentErrorf("case %d was merged into case %d", c.IssueID, c.MergedIntoIssueID)
	}
	has, err := moderation_model.HasActiveWarningForCase(ctx, c.TargetUserID, c.IssueID, timeutil.TimeStamp(now.Unix()))
	if err != nil {
		return nil, fmt.Errorf("check earlier warning: %w", err)
	}
	if has {
		return nil, ErrAlreadyWarned
	}
	sanction := &moderation_model.Sanction{
		UserID:              c.TargetUserID,
		Kind:                moderation_model.SanctionWarning,
		Status:              moderation_model.SanctionActive,
		EndsUnix:            timeutil.TimeStamp(now.AddDate(0, WarningMonths, 0).Unix()),
		CaseIssueID:         c.IssueID,
		ConversationIssueID: conversationIssueID,
		CreatedBy:           doer.ID,
	}
	if err := moderation_model.InsertSanction(ctx, sanction); err != nil {
		return nil, fmt.Errorf("insert warning: %w", err)
	}
	if err := moderation_model.InsertAudit(ctx, &moderation_model.Audit{
		ActorID:             doer.ID,
		ActorRole:           actorRole(doer),
		Action:              moderation_model.AuditWarned,
		CaseIssueID:         c.IssueID,
		ConversationIssueID: conversationIssueID,
		TargetUserID:        c.TargetUserID,
		TargetRepoID:        c.TargetRepoID,
		Reason:              c.Reason,
		Summary:             "until:" + sanction.EndsUnix.AsTime().UTC().Format(time.DateOnly),
	}); err != nil {
		return nil, fmt.Errorf("insert audit entry: %w", err)
	}
	return sanction, nil
}
