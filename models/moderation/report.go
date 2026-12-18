// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"

	"code.gitea.io/gitea/models/db"
	"code.gitea.io/gitea/modules/timeutil"

	"xorm.io/builder"
)

// Verdict is the moderator's verdict on one reason. The outcome/* label mirrors it.
type Verdict string

const (
	VerdictPending   Verdict = "pending"
	VerdictUpheld    Verdict = "upheld"
	VerdictDismissed Verdict = "dismissed"
	// VerdictClosed: the case closed without a decision on it, because another case removed
	// the whole article (ResolutionArticleRemoved). The reporter is told the article was removed.
	VerdictClosed Verdict = "closed"
)

// Report is the moderation data of a reason issue: one reason of one submission. The text the
// reporter is told about the verdict is the case's ReporterNote.
type Report struct {
	IssueID      int64  `xorm:"pk"`
	SubmissionID int64  `xorm:"INDEX NOT NULL"`
	CaseIssueID  int64  `xorm:"INDEX NOT NULL"`
	ReporterID   int64  `xorm:"INDEX NOT NULL"`
	Reason       Reason `xorm:"VARCHAR(32) INDEX NOT NULL"`

	Verdict     Verdict `xorm:"VARCHAR(16) INDEX NOT NULL DEFAULT 'pending'"`
	VerdictBy   int64   `xorm:"NOT NULL DEFAULT 0"`
	VerdictUnix timeutil.TimeStamp
	OnHold      bool `xorm:"INDEX NOT NULL DEFAULT false"` // Story 2.7

	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*Report) TableName() string { return "moderation_report" }

// InsertReport records the moderation data of a new reason issue. A report starts pending.
func InsertReport(ctx context.Context, r *Report) error {
	if r.Verdict == "" {
		// xorm inserts the zero value, so the column's default never applies
		r.Verdict = VerdictPending
	}
	return db.Insert(ctx, r)
}

// CountReportsByReporter counts a reader's reports, one per reason reported, and how many of
// them a moderator upheld: the "Your reports: N filed · M upheld." of the report confirmation.
// It is one query.
func CountReportsByReporter(ctx context.Context, reporterID int64) (filed, upheld int64, err error) {
	if reporterID <= 0 {
		return 0, 0, nil
	}
	var row struct {
		Filed  int64 `xorm:"filed"`
		Upheld int64 `xorm:"upheld"`
	}
	// (the verdict is a constant of this package, so it is written into the query)
	_, err = db.GetEngine(ctx).Table("moderation_report").
		Select("COUNT(*) AS filed, COALESCE(SUM(CASE WHEN verdict = '" + string(VerdictUpheld) + "' THEN 1 ELSE 0 END), 0) AS upheld").
		Where(builder.Eq{"reporter_id": reporterID}).
		Get(&row)
	return row.Filed, row.Upheld, err
}

// FindReportsBySubmission returns a submission's reports.
func FindReportsBySubmission(ctx context.Context, submissionID int64) ([]*Report, error) {
	reports := make([]*Report, 0, 2)
	return reports, db.GetEngine(ctx).Where(builder.Eq{"submission_id": submissionID}).Asc("issue_id").Find(&reports)
}

// FindReportsByCase returns a case's reports.
func FindReportsByCase(ctx context.Context, caseIssueID int64) ([]*Report, error) {
	reports := make([]*Report, 0, 4)
	return reports, db.GetEngine(ctx).Where(builder.Eq{"case_issue_id": caseIssueID}).Asc("issue_id").Find(&reports)
}

// FindDecidableReports returns the case's reports that a decision gives a verdict to: those
// still pending and not on hold (held reports wait for Story 2.7's release), oldest first.
func FindDecidableReports(ctx context.Context, caseIssueID int64) ([]*Report, error) {
	return FindReportsWithVerdicts(ctx, caseIssueID, []Verdict{VerdictPending})
}

// FindReportsWithVerdicts returns the case's reports not on hold whose verdict is one of
// verdicts, oldest first: what SetReportVerdicts with the same from changes.
func FindReportsWithVerdicts(ctx context.Context, caseIssueID int64, verdicts []Verdict) ([]*Report, error) {
	reports := make([]*Report, 0, 4)
	return reports, db.GetEngine(ctx).
		Where(builder.Eq{"case_issue_id": caseIssueID, "on_hold": false}.And(builder.In("verdict", verdicts))).
		Asc("issue_id").Find(&reports)
}

// SetReportVerdicts gives the verdict to the case's reports whose verdict is one of from, held
// reports left out, in one statement. It returns how many reports it changed.
func SetReportVerdicts(ctx context.Context, caseIssueID int64, from []Verdict, to Verdict, by int64, now timeutil.TimeStamp) (int64, error) {
	if len(from) == 0 {
		return 0, nil
	}
	return db.GetEngine(ctx).
		Where(builder.Eq{"case_issue_id": caseIssueID, "on_hold": false}.And(builder.In("verdict", from))).
		Cols("verdict", "verdict_by", "verdict_unix").
		Update(&Report{Verdict: to, VerdictBy: by, VerdictUnix: now})
}

// FirstReportSubmissionIDs returns, for each case, the submission of its first report: the one
// that opened it. A case merged into another keeps its reports there, so the merged-into case's
// first report may come from either.
func FirstReportSubmissionIDs(ctx context.Context, caseIssueIDs []int64) (map[int64]int64, error) {
	firsts := make(map[int64]int64, len(caseIssueIDs))
	if len(caseIssueIDs) == 0 {
		return firsts, nil
	}
	var rows []struct {
		CaseIssueID int64
		FirstID     int64
	}
	if err := db.GetEngine(ctx).Table("moderation_report").
		Select("case_issue_id, MIN(issue_id) AS first_id").
		In("case_issue_id", caseIssueIDs).
		GroupBy("case_issue_id").
		Find(&rows); err != nil {
		return nil, err
	}
	reportIDs := make([]int64, len(rows))
	for i, r := range rows {
		reportIDs[i] = r.FirstID
	}
	if len(reportIDs) == 0 {
		return firsts, nil
	}
	reports := make([]*Report, 0, len(reportIDs))
	if err := db.GetEngine(ctx).In("issue_id", reportIDs).Find(&reports); err != nil {
		return nil, err
	}
	for _, r := range reports {
		firsts[r.CaseIssueID] = r.SubmissionID
	}
	return firsts, nil
}

// CountCaseReporters counts each case's distinct reporters, reports on hold left out: the
// queue's "Reported by N users". A case with none isn't in the map.
func CountCaseReporters(ctx context.Context, caseIssueIDs []int64) (map[int64]int64, error) {
	counts := make(map[int64]int64, len(caseIssueIDs))
	if len(caseIssueIDs) == 0 {
		return counts, nil
	}
	var rows []struct {
		CaseIssueID int64
		N           int64
	}
	if err := db.GetEngine(ctx).Table("moderation_report").
		Select("case_issue_id, COUNT(DISTINCT reporter_id) AS n").
		In("case_issue_id", caseIssueIDs).
		And(builder.Eq{"on_hold": false}).
		GroupBy("case_issue_id").
		Find(&rows); err != nil {
		return nil, err
	}
	for _, r := range rows {
		counts[r.CaseIssueID] = r.N
	}
	return counts, nil
}

// FindPendingSubmissionsForReason returns the submissions behind the reporter's pending reports
// of a reason on a case: what the duplicate rule compares a new anchor with.
func FindPendingSubmissionsForReason(ctx context.Context, caseIssueID, reporterID int64, reason Reason) ([]*Submission, error) {
	subs := make([]*Submission, 0, 1)
	return subs, db.GetEngine(ctx).
		Where(builder.In("id", builder.Select("submission_id").From("moderation_report").Where(builder.Eq{
			"case_issue_id": caseIssueID,
			"reporter_id":   reporterID,
			"reason":        reason,
			"verdict":       VerdictPending,
		}))).
		Find(&subs)
}

// MoveReports moves every report of a case to another case (a merge).
func MoveReports(ctx context.Context, fromCaseIssueID, intoCaseIssueID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"case_issue_id": fromCaseIssueID}).
		Cols("case_issue_id").Update(&Report{CaseIssueID: intoCaseIssueID})
	return err
}
