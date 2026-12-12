// Copyright 2026 okTurtles Foundation. All rights reserved.
// SPDX-License-Identifier: MIT

package moderation

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"code.gitea.io/gitea/models/db"
	issues_model "code.gitea.io/gitea/models/issues"
	moderation_model "code.gitea.io/gitea/models/moderation"
	user_model "code.gitea.io/gitea/models/user"
	"code.gitea.io/gitea/modules/container"
	"code.gitea.io/gitea/modules/globallock"
	issue_indexer "code.gitea.io/gitea/modules/indexer/issues"
	"code.gitea.io/gitea/modules/log"
	"code.gitea.io/gitea/modules/setting"
	"code.gitea.io/gitea/modules/timeutil"
	"code.gitea.io/gitea/modules/util"
)

// Why taking, assigning or unassigning a case was refused. The web handlers map each to a code
// for the page's copy.
var (
	ErrAtLimit         = errors.New("you already hold as many cases as you can")
	ErrNoneLeft        = errors.New("no unassigned case can be taken")
	ErrAlreadyAssigned = errors.New("the case is already assigned")
	ErrEscalated       = errors.New("the case is escalated: only a site admin can take it")
	ErrOwnCase         = errors.New("the case is about your article or you, or you reported it")
	ErrCaseClosed      = errors.New("the case is closed")
	ErrNotYours        = errors.New("the case isn't assigned to you")
)

// maxTakeRounds bounds how many times Take next asks the queue for more cases when others take
// the ones it found first.
const maxTakeRounds = 5

// AssignResult is what TakeNext, AssignToMe and UnassignMe did.
type AssignResult struct {
	Taken    []*issues_model.Issue // the case issues the doer was given; empty for UnassignMe
	Mine     int                   // the doer's open cases after the action
	RoomLeft int                   // cases the doer can still take
}

// Locks, always taken in this order: the doer's take lock (it guards their limit), then the
// case's assign lock (it guards its assignee). Nothing takes them the other way round. They
// are global locks, so they hold across processes with a Redis locker.
func takeLockKey(doerID int64) string {
	return fmt.Sprintf("moderation:take:%d", doerID)
}

func assignLockKey(caseIssueID int64) string {
	return fmt.Sprintf("moderation:assign:case:%d", caseIssueID)
}

func actorRole(doer *user_model.User) moderation_model.ActorRole {
	if doer.IsAdmin {
		return moderation_model.ActorAdmin
	}
	return moderation_model.ActorModerator
}

func requireModerator(ctx context.Context, doer *user_model.User) error {
	ok, err := IsModerator(ctx, doer)
	if err != nil {
		return fmt.Errorf("check moderator: %w", err)
	}
	if !ok {
		return util.NewPermissionDeniedErrorf("only moderators can take cases")
	}
	return nil
}

// TakeNext gives the doer the most urgent cases nobody holds (Take next case, Take next N), in
// the queue's priority order, whatever the page's tab or filters. count is clamped to the room
// left under [moderation] MAX_ASSIGNED_CASES. Escalated cases and the doer's own are never
// taken. A case another moderator takes in between is skipped for the next one.
func TakeNext(ctx context.Context, doer *user_model.User, count int) (*AssignResult, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return nil, err
	}
	if count < 1 {
		return nil, util.NewInvalidArgumentErrorf("count must be at least 1")
	}
	release, err := globallock.Lock(ctx, takeLockKey(doer.ID))
	if err != nil {
		return nil, fmt.Errorf("lock the moderator's cases: %w", err)
	}
	defer release()

	mine, err := moderation_model.CountOpenAssignedCases(ctx, doer.ID)
	if err != nil {
		return nil, fmt.Errorf("count assigned cases: %w", err)
	}
	room := setting.Moderation.MaxAssignedCases - int(mine)
	if room <= 0 {
		return nil, ErrAtLimit
	}
	want := min(count, room)

	var taken []*issues_model.Issue
	tried := make(container.Set[int64])
rounds:
	for round := 0; round < maxTakeRounds && len(taken) < want; round++ {
		// Cases taken since the last round, by the doer or anyone, are no longer unassigned.
		// The ones tried and refused may still be listed, so ask for that many more.
		refused := len(tried) - len(taken)
		candidates, _, err := moderation_model.FindQueueCases(ctx, &moderation_model.QueueOptions{
			DoerID:      doer.ID,
			DoerIsAdmin: doer.IsAdmin,
			State:       moderation_model.QueueOpen,
			Sort:        moderation_model.QueueSortPriority,
			Assignee:    moderation_model.QueueUnassigned,
			Takeable:    true,
			Page:        1,
			PageSize:    want - len(taken) + refused,
		})
		if err != nil {
			if len(taken) > 0 {
				log.Error("moderation: Take next stopped after %d cases: %v", len(taken), err)
				break
			}
			return nil, err
		}
		progressed := false
		for _, candidate := range candidates {
			if len(taken) == want {
				break
			}
			if !tried.Add(candidate.ID) {
				continue
			}
			progressed = true
			issue, err := lockAndAssign(ctx, doer, candidate.ID, false)
			switch {
			case err == nil:
				taken = append(taken, issue)
			case errors.Is(err, ErrAlreadyAssigned), errors.Is(err, ErrCaseClosed),
				errors.Is(err, ErrEscalated), errors.Is(err, ErrOwnCase):
				// changed since the query: try the next one
			case len(taken) > 0:
				// Each case is committed on its own: keep the ones already taken rather than
				// answer an error while the doer holds them. ErrAtLimit lands here when the
				// doer's count rose during the loop (a held case reopened).
				if !errors.Is(err, ErrAtLimit) {
					log.Error("moderation: Take next stopped after %d cases: %v", len(taken), err)
				}
				break rounds
			default:
				return nil, err
			}
		}
		if !progressed {
			break
		}
	}
	if len(taken) == 0 {
		return nil, ErrNoneLeft
	}
	// The cases are taken even if the request was cancelled meanwhile: count them anyway.
	return assignResult(context.WithoutCancel(ctx), doer, taken)
}

// AssignToMe assigns a case to the doer (Assign to me). It is refused at the limit, on a case
// someone holds, on a closed case, on one of the doer's own cases, and on an escalated case
// unless the doer is a site admin.
func AssignToMe(ctx context.Context, doer *user_model.User, caseIssueID int64) (*AssignResult, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return nil, err
	}
	release, err := globallock.Lock(ctx, takeLockKey(doer.ID))
	if err != nil {
		return nil, fmt.Errorf("lock the moderator's cases: %w", err)
	}
	defer release()
	issue, err := lockAndAssign(ctx, doer, caseIssueID, doer.IsAdmin)
	if err != nil {
		return nil, err
	}
	return assignResult(ctx, doer, []*issues_model.Issue{issue})
}

// UnassignMe gives one of the doer's cases back to the queue (Unassign me). A waiting case
// keeps its WaitingOn and comes back still marked as waiting; its Attention is kept too.
func UnassignMe(ctx context.Context, doer *user_model.User, caseIssueID int64) (*AssignResult, error) {
	if err := requireModerator(ctx, doer); err != nil {
		return nil, err
	}
	// Only the case's lock: giving a case back can't take the doer over their limit.
	err := inCaseLock(ctx, caseIssueID, func(ctx context.Context) error {
		issue, c, err := getCaseIssue(ctx, caseIssueID)
		if err != nil {
			return err
		}
		if issue.IsClosed {
			return ErrCaseClosed
		}
		// The toggle removes or adds by issue.Assignees: it must be loaded, or it would add
		// the doer a second time.
		if err := issue.LoadAssignees(ctx); err != nil {
			return fmt.Errorf("load assignees: %w", err)
		}
		if !slices.ContainsFunc(issue.Assignees, func(u *user_model.User) bool { return u.ID == doer.ID }) {
			return ErrNotYours
		}
		if _, _, err := issues_model.ToggleIssueAssignee(ctx, issue, doer, doer.ID); err != nil {
			return fmt.Errorf("unassign case: %w", err)
		}
		// The toggle took the doer out of issue.Assignees. A case has one assignee; if another
		// is left, it is still held, and keeps its timer.
		if len(issue.Assignees) == 0 {
			if err := moderation_model.EndAssignment(ctx, c.IssueID); err != nil {
				return fmt.Errorf("end assignment: %w", err)
			}
		}
		return insertAssignAudit(ctx, doer.ID, actorRole(doer), moderation_model.AuditReturnedToQueue, c, "released")
	})
	if err != nil {
		return nil, err
	}
	issue_indexer.UpdateIssueIndexer(ctx, caseIssueID)
	return assignResult(ctx, doer, nil)
}

// lockAndAssign assigns one case to the doer under its lock. The caller holds the doer's take
// lock. Everything is checked again inside the transaction: the page the doer saw, or the
// queue query TakeNext ran, may be out of date.
func lockAndAssign(ctx context.Context, doer *user_model.User, caseIssueID int64, allowEscalated bool) (*issues_model.Issue, error) {
	var issue *issues_model.Issue
	err := inCaseLock(ctx, caseIssueID, func(ctx context.Context) error {
		var c *moderation_model.Case
		var err error
		if issue, c, err = getCaseIssue(ctx, caseIssueID); err != nil {
			return err
		}
		if issue.IsClosed {
			return ErrCaseClosed
		}
		// Loaded for the toggle too, which adds or removes by issue.Assignees.
		if err := issue.LoadAssignees(ctx); err != nil {
			return fmt.Errorf("load assignees: %w", err)
		}
		if len(issue.Assignees) > 0 {
			return ErrAlreadyAssigned
		}
		if c.NeedsAdmin && !allowEscalated {
			return ErrEscalated
		}
		own, err := moderation_model.OwnCaseIssueIDs(ctx, doer.ID, []int64{issue.ID})
		if err != nil {
			return err
		}
		if own.Contains(issue.ID) {
			return ErrOwnCase
		}
		// The limit is enforced here, under the doer's lock, and nowhere else: the page's
		// RoomLeft and CanAct are only what it shows.
		mine, err := moderation_model.CountOpenAssignedCases(ctx, doer.ID)
		if err != nil {
			return fmt.Errorf("count assigned cases: %w", err)
		}
		if int(mine) >= setting.Moderation.MaxAssignedCases {
			return ErrAtLimit
		}
		// The model-level toggle writes the timeline comment and nests in this transaction.
		// It sends no email, UI notification or webhook (foundations decisions 8).
		if _, _, err := issues_model.ToggleIssueAssignee(ctx, issue, doer, doer.ID); err != nil {
			return fmt.Errorf("assign case: %w", err)
		}
		if err := moderation_model.StartAssignment(ctx, c.IssueID, timeutil.TimeStampNow()); err != nil {
			return fmt.Errorf("start assignment: %w", err)
		}
		return insertAssignAudit(ctx, doer.ID, actorRole(doer), moderation_model.AuditTaken, c, "")
	})
	if err != nil {
		return nil, err
	}
	issue_indexer.UpdateIssueIndexer(ctx, issue.ID)
	return issue, nil
}

// inCaseLock runs fn in a transaction under the case's assign lock, released on every path. The
// caller updates the issue indexer after it returns, outside the lock.
func inCaseLock(ctx context.Context, caseIssueID int64, fn func(ctx context.Context) error) error {
	release, err := globallock.Lock(ctx, assignLockKey(caseIssueID))
	if err != nil {
		return fmt.Errorf("lock the case: %w", err)
	}
	defer release()
	return db.WithTx(ctx, fn)
}

// getCaseIssue returns a case issue and its case. An issue that isn't a case is NotExist.
func getCaseIssue(ctx context.Context, caseIssueID int64) (*issues_model.Issue, *moderation_model.Case, error) {
	c, err := moderation_model.GetCase(ctx, caseIssueID)
	if err != nil {
		return nil, nil, fmt.Errorf("get case %d: %w", caseIssueID, err)
	}
	if c == nil {
		return nil, nil, util.NewNotExistErrorf("issue %d isn't a case", caseIssueID)
	}
	issue, err := issues_model.GetIssueByID(ctx, caseIssueID)
	if err != nil {
		return nil, nil, fmt.Errorf("get case issue %d: %w", caseIssueID, err)
	}
	return issue, c, nil
}

func insertAssignAudit(ctx context.Context, actorID int64, role moderation_model.ActorRole, action moderation_model.AuditAction, c *moderation_model.Case, summary string) error {
	if err := moderation_model.InsertAudit(ctx, &moderation_model.Audit{
		ActorID:      actorID,
		ActorRole:    role,
		Action:       action,
		CaseIssueID:  c.IssueID,
		TargetUserID: c.TargetUserID,
		TargetRepoID: c.TargetRepoID,
		Reason:       c.Reason,
		Summary:      summary,
	}); err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	return nil
}

// assignResult counts the doer's cases after the action.
func assignResult(ctx context.Context, doer *user_model.User, taken []*issues_model.Issue) (*AssignResult, error) {
	mine, err := moderation_model.CountOpenAssignedCases(ctx, doer.ID)
	if err != nil {
		return nil, fmt.Errorf("count assigned cases: %w", err)
	}
	return &AssignResult{
		Taken:    taken,
		Mine:     int(mine),
		RoomLeft: max(setting.Moderation.MaxAssignedCases-int(mine), 0),
	}, nil
}
