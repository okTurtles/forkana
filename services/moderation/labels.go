// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"fmt"

	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	user_model "code.gitea.io/gitea/models/user"
)

// syncDecisionLabels writes the decision's label projection on a case (foundations decisions
// 1.2): decision/<Decision>, resolution/<Resolution> and status/needs-admin. The decision/* and
// resolution/* labels are exclusive, so adding one removes the one before it; needs-admin is
// added or removed. The caller has set the case's fields first.
func syncDecisionLabels(ctx context.Context, issue *issues_model.Issue, c *moderation_model.Case, labels map[string]*issues_model.Label, doer *user_model.User) error {
	if c.Decision != "" {
		if err := addLabel(ctx, issue, labels, "decision/"+c.Decision, doer); err != nil {
			return err
		}
	}
	if c.Resolution != "" {
		if err := addLabel(ctx, issue, labels, "resolution/"+c.Resolution, doer); err != nil {
			return err
		}
	}
	needsAdmin := labels[moderation_model.LabelStatusNeedsAdmin]
	if c.NeedsAdmin {
		return addLabel(ctx, issue, labels, moderation_model.LabelStatusNeedsAdmin, doer)
	}
	if !issues_model.HasIssueLabel(ctx, issue.ID, needsAdmin.ID) {
		return nil
	}
	if err := issues_model.DeleteIssueLabel(ctx, issue, needsAdmin, doer); err != nil {
		return fmt.Errorf("remove label %q: %w", needsAdmin.Name, err)
	}
	return nil
}

// syncReportOutcome writes a reason issue's outcome/* label from its verdict. A pending or
// closed verdict has no outcome label.
func syncReportOutcome(ctx context.Context, reportIssue *issues_model.Issue, verdict moderation_model.Verdict, labels map[string]*issues_model.Label, doer *user_model.User) error {
	switch verdict {
	case moderation_model.VerdictUpheld:
		return addLabel(ctx, reportIssue, labels, moderation_model.LabelOutcomeUpheld, doer)
	case moderation_model.VerdictDismissed:
		return addLabel(ctx, reportIssue, labels, moderation_model.LabelOutcomeDismissed, doer)
	}
	return nil
}

// addLabel adds one of the moderation labels to an issue, replacing the label of the same
// exclusive scope. coreLabelsByName has checked that they all exist.
func addLabel(ctx context.Context, issue *issues_model.Issue, labels map[string]*issues_model.Label, name string, doer *user_model.User) error {
	label := labels[name]
	if label == nil {
		return fmt.Errorf("moderation label %q is missing", name)
	}
	// NewIssueLabel removes the scope's other label only from issue.Labels: load them first.
	if err := issue.LoadLabels(ctx); err != nil {
		return fmt.Errorf("load labels: %w", err)
	}
	if err := issues_model.NewIssueLabel(ctx, issue, label, doer); err != nil {
		return fmt.Errorf("set label %q: %w", name, err)
	}
	return nil
}
