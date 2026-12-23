package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

func (s *Server) CompleteTask(ctx context.Context, req *connect.Request[v1.CompleteTaskRequest]) (*connect.Response[v1.CompleteTaskResponse], error) {
	taskID := req.Msg.GetTaskId()
	childID := req.Msg.GetChildId()
	if taskID == "" || childID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("task_id and child_id are required"))
	}
	dueDate := req.Msg.GetDueDate()
	if dueDate != "" {
		if _, err := scheduling.ParseDate(dueDate); err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid due_date: %w", err))
		}
	}

	task, err := s.getTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if dueDate == "" {
		today, _, err := s.familyToday(ctx, s.ro, task.FamilyId)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		dueDate = scheduling.FormatDate(today)
	}
	if !s.authorizedForDashboard(ctx, task.FamilyId) {
		if err := s.requireMembership(ctx, task.FamilyId); err != nil {
			return nil, err
		}
		if err := s.requireSelfOrParent(ctx, task.FamilyId, childID); err != nil {
			return nil, err
		}
	}

	var childFamilyID, childName string
	if err := s.ro.QueryRowContext(ctx, `SELECT family_id, name FROM users WHERE id = ? AND role = 'child'`, childID).Scan(&childFamilyID, &childName); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("child not found"))
		}
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if childFamilyID != task.FamilyId {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("child does not belong to the task's family"))
	}
	if !containsString(task.ChildIds, childID) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("child is not assigned to this task"))
	}
	if err := s.checkCompletionDate(ctx, task, childID, dueDate, true); err != nil {
		return nil, err
	}

	id := newID()
	now := nowUTC()
	priceCents := task.GetPrice().GetCents()
	// The task's title, description, icon and price are copied onto the row
	// here and never revisited: this is the moment the occurrence becomes
	// history, and history has to keep saying what it said.
	//
	// On conflict, only completed_at is set, and only when the row isn't
	// already complete. The row may exist for either of two reasons and
	// both are handled by that: it was frozen by an earlier task edit (so
	// it needs completing, at the amount it was frozen at, not the task's
	// current price), or it is already a completion and this is a duplicate
	// submit (so nothing should change at all).
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO task_occurrences (id, task_id, child_id, family_id, due_date, amount_cents, completed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (task_id, child_id, due_date) DO UPDATE SET completed_at = excluded.completed_at
		 WHERE task_occurrences.completed_at IS NULL`,
		id, taskID, childID, task.FamilyId, dueDate, priceCents, formatTime(now),
	)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("complete task: %w", err))
	}

	row := s.ro.QueryRowContext(ctx,
		`SELECT `+occurrenceColumns+` FROM task_occurrences WHERE task_id = ? AND child_id = ? AND due_date = ?`,
		taskID, childID, dueDate,
	)
	occurrence, err := scanOccurrence(row)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	labelOccurrence(occurrence, task, childName)

	// Only a completion that actually happened is news. A repeated submit
	// (a double tap, a retry) changes no row, and used to notify the family
	// again each time.
	if n, _ := res.RowsAffected(); n > 0 {
		// Resolved here, not in the goroutine: it reads the request's
		// context, which is canceled once the handler returns.
		actingUserID := s.actingUserID(ctx, task.FamilyId)
		s.background.Go(func() {
			s.notifyTaskCompleted(task.FamilyId, actingUserID, childName, task.GetTitle(), occurrence.GetAmount().GetCents())
		})
	}

	return connect.NewResponse(&v1.CompleteTaskResponse{Occurrence: occurrence}), nil
}

func (s *Server) UncompleteTask(ctx context.Context, req *connect.Request[v1.UncompleteTaskRequest]) (*connect.Response[v1.UncompleteTaskResponse], error) {
	taskID := req.Msg.GetTaskId()
	childID := req.Msg.GetChildId()
	dueDate := req.Msg.GetDueDate()
	if taskID == "" || childID == "" || dueDate == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("task_id, child_id and due_date are required"))
	}
	task, err := s.getTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if !s.authorizedForDashboard(ctx, task.FamilyId) {
		if err := s.requireMembership(ctx, task.FamilyId); err != nil {
			return nil, err
		}
		if err := s.requireSelfOrParent(ctx, task.FamilyId, childID); err != nil {
			return nil, err
		}
	}
	if _, err := scheduling.ParseDate(dueDate); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid due_date: %w", err))
	}
	if err := s.checkCompletionDate(ctx, task, childID, dueDate, false); err != nil {
		return nil, err
	}
	// Clears the completion but keeps the row, rather than deleting it. The
	// row may have been frozen by an earlier task edit, in which case it
	// carries what this occurrence was worth on the day and deleting it
	// would hand that back to the task's current price. Keeping it also
	// means un-ticking and re-ticking a chore can't change what it pays.
	if _, err := s.db.ExecContext(ctx,
		`UPDATE task_occurrences SET completed_at = NULL WHERE task_id = ? AND child_id = ? AND due_date = ?`,
		taskID, childID, dueDate,
	); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("uncomplete task: %w", err))
	}
	return connect.NewResponse(&v1.UncompleteTaskResponse{}), nil
}

// Upper bound on a page of occurrences, applied when the caller asks for
// one. An unlimited request is still allowed (History's "all time" search
// relies on it); this only caps what an explicit limit can ask for.
const maxOccurrencesLimit = 100

// checkCompletionDate decides whether dueDate is a date the caller may
// complete (or, with completing false, uncomplete) task for childID.
//
// Without it, CompleteTask recorded an occurrence for any date at all, and
// since a balance sums every completed row, a child's login, an API key or
// a leaked kiosk key could tick a chore for every day of 2030 and be owed
// for each. So:
//
//   - Nothing after the family's today. With no time zone set yet the
//     server counts in UTC, so one day of slack keeps a family east of UTC
//     able to tick off the first hours of their day.
//   - Only a parent reaches further back than yesterday. A child's Today
//     tab and the kiosk only ever show today; parents backfill from
//     History. Yesterday stays open so a chore done just before midnight
//     isn't lost to a slow tap or a device clock.
//   - Completing needs a real occurrence: one already stored (a frozen or
//     earlier completion), or a date the task's schedule is due on, on or
//     after the day it was created, while it isn't paused — exactly what
//     ListTaskOccurrences would show.
func (s *Server) checkCompletionDate(ctx context.Context, task *v1.Task, childID, dueDate string, completing bool) error {
	due, err := scheduling.ParseDate(dueDate)
	if err != nil {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("invalid due_date: %w", err))
	}
	today, tzSet, err := s.familyToday(ctx, s.ro, task.FamilyId)
	if err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}
	latest := today
	if !tzSet {
		latest = today.AddDate(0, 0, 1)
	}
	if due.After(latest) {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("due_date is in the future"))
	}
	if due.Before(today.AddDate(0, 0, -1)) && s.requireParent(ctx, task.FamilyId) != nil {
		return connect.NewError(connect.CodePermissionDenied, errors.New("only a parent can change a chore from before yesterday"))
	}
	if !completing {
		return nil
	}

	var stored int
	err = s.ro.QueryRowContext(ctx,
		`SELECT 1 FROM task_occurrences WHERE task_id = ? AND child_id = ? AND due_date = ?`,
		task.GetId(), childID, dueDate,
	).Scan(&stored)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return connect.NewError(connect.CodeInternal, err)
	}

	notDue := connect.NewError(connect.CodeInvalidArgument, errors.New("task is not due on due_date"))
	if !task.GetActive() {
		return notDue
	}
	if created, err := taskCreatedDate(task); err == nil && due.Before(created) {
		return notDue
	}
	// With no stored row, a date from before the last edit wasn't this
	// child's to do: see freezeOccurrences.
	since, err := s.taskSinceByFamily(ctx, task.GetFamilyId())
	if err != nil {
		return connect.NewError(connect.CodeInternal, err)
	}
	if dueDate < since[task.GetId()].derivedFrom {
		return notDue
	}
	spec, err := specFromSchedule(task.GetSchedule(), nowUTC())
	if err != nil {
		return notDue
	}
	ok, err := spec.IsDue(due)
	if err != nil || !ok {
		return notDue
	}
	return nil
}
