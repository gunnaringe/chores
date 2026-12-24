package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

// Rotation: children taking turns at a chore. Whose turn a date is is worked
// out from the schedule, counting from tasks.rotation_from, and not stored.
// Only a turn swapped for one day is, in turn_swaps, on top of that.
// Anything that would change the answer for the past (the order, the
// schedule, handing someone the turn) freezes the past first and starts
// counting again from today.

func rotationToDB(r v1.TaskRotation) (string, error) {
	switch r {
	case v1.TaskRotation_TASK_ROTATION_UNSPECIFIED:
		return "", nil
	case v1.TaskRotation_TASK_ROTATION_EACH_TIME:
		return "each_time", nil
	case v1.TaskRotation_TASK_ROTATION_WEEKLY:
		return "weekly", nil
	}
	return "", fmt.Errorf("invalid rotation %d", r)
}

func rotationFromDB(v string) v1.TaskRotation {
	switch v {
	case "each_time":
		return v1.TaskRotation_TASK_ROTATION_EACH_TIME
	case "weekly":
		return v1.TaskRotation_TASK_ROTATION_WEEKLY
	}
	return v1.TaskRotation_TASK_ROTATION_UNSPECIFIED
}

// turnFunc reports whether a task falls to a child on a date it's due on.
// Always true without a rotation. end is the last date it will be asked about.
// swaps are the task's swapped turns; nil answers as if there were none.
func turnFunc(t *v1.Task, spec scheduling.Spec, end time.Time, swaps map[string]string) (func(childID, date string) bool, error) {
	children := t.GetChildIds()
	if t.GetRotation() == v1.TaskRotation_TASK_ROTATION_UNSPECIFIED || len(children) == 0 {
		return func(string, string) bool { return true }, nil
	}
	from, err := scheduling.ParseDate(t.GetRotationFrom())
	if err != nil {
		return nil, err
	}
	turns, err := spec.Turns(from, end, t.GetRotation() == v1.TaskRotation_TASK_ROTATION_WEEKLY)
	if err != nil {
		return nil, err
	}
	return func(childID, date string) bool {
		if swapped, ok := swaps[date]; ok {
			return swapped == childID
		}
		return children[turns[date]%len(children)] == childID
	}, nil
}

// turnChild is whose turn it is on the first due date from today on, leaving
// swaps out: edits count the turns on from it.
func turnChild(t *v1.Task, today time.Time) string {
	if t.GetRotation() == v1.TaskRotation_TASK_ROTATION_UNSPECIFIED || len(t.GetChildIds()) == 0 {
		return ""
	}
	first := t.GetChildIds()[0]
	spec, err := specFromSchedule(t.GetSchedule(), today)
	if err != nil {
		return first
	}
	// Far enough for a weekly task's longest interval and a yearly cron.
	end := today.AddDate(0, 0, 53*7)
	dates, err := spec.DatesBetween(today, end)
	if err != nil || len(dates) == 0 {
		return first
	}
	mine, err := turnFunc(t, spec, dates[0], nil)
	if err != nil {
		return first
	}
	for _, id := range t.GetChildIds() {
		if mine(id, scheduling.FormatDate(dates[0])) {
			return id
		}
	}
	return first
}

// passTurn is who has the turn once children is who's left: current if they
// still are, otherwise the next in the old order.
func passTurn(order []string, current string, children []string) string {
	at := max(slices.Index(order, current), 0)
	for i := range order {
		if id := order[(at+i)%len(order)]; slices.Contains(children, id) {
			return id
		}
	}
	return children[0]
}

// startWith turns the order around so that first comes first.
func startWith(order []string, first string) []string {
	at := max(slices.Index(order, first), 0)
	return append(slices.Clone(order[at:]), order[:at]...)
}

func sameRotation(a, b []string) bool {
	return len(a) == len(b) && (len(a) == 0 || slices.Equal(a, startWith(b, a[0])))
}

// leaveRotations takes a child who is being removed out of the turns they're
// part of. Dropping them from the order alone would shift whose turn every
// earlier date was. Deleted tasks count too: their past still shows.
func (s *Server) leaveRotations(ctx context.Context, q querier, tasks []*v1.Task, childID string, today time.Time) error {
	for _, t := range tasks {
		if t.GetRotation() == v1.TaskRotation_TASK_ROTATION_UNSPECIFIED || !containsString(t.GetChildIds(), childID) || len(t.GetChildIds()) < 2 {
			continue
		}
		// A paused task's past is stored already.
		if t.GetActive() {
			if err := s.freezeOccurrences(ctx, q, t, today); err != nil {
				return err
			}
		}
		left := slices.DeleteFunc(slices.Clone(t.GetChildIds()), func(id string) bool { return id == childID })
		todayStr := scheduling.FormatDate(today)
		if _, err := q.ExecContext(ctx,
			`UPDATE tasks SET rotation_from = ?, derived_from = CASE WHEN active THEN ? ELSE derived_from END WHERE id = ?`,
			todayStr, todayStr, t.GetId(),
		); err != nil {
			return err
		}
		if err := s.setTaskAssignments(ctx, q, t.GetId(), startWith(left, passTurn(t.GetChildIds(), turnChild(t, today), left))); err != nil {
			return err
		}
	}
	return nil
}

// turnSwaps is the family's swapped turns: task id -> date -> child id.
func (s *Server) turnSwaps(ctx context.Context, q querier, familyID string) (map[string]map[string]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT w.task_id, w.due_date, w.child_id FROM turn_swaps w JOIN tasks t ON t.id = w.task_id WHERE t.family_id = ?`, familyID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	swaps := map[string]map[string]string{}
	for rows.Next() {
		var taskID, date, childID string
		if err := rows.Scan(&taskID, &date, &childID); err != nil {
			return nil, err
		}
		if swaps[taskID] == nil {
			swaps[taskID] = map[string]string{}
		}
		swaps[taskID][date] = childID
	}
	return swaps, rows.Err()
}

func (s *Server) SwapTurn(ctx context.Context, req *connect.Request[v1.SwapTurnRequest]) (*connect.Response[v1.SwapTurnResponse], error) {
	taskID, childID, dueDate := req.Msg.GetTaskId(), req.Msg.GetChildId(), req.Msg.GetDueDate()
	if taskID == "" || childID == "" || dueDate == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("task_id, due_date and child_id are required"))
	}
	task, err := s.getTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if err := s.requireParent(ctx, task.FamilyId); err != nil {
		return nil, err
	}
	if task.GetRotation() == v1.TaskRotation_TASK_ROTATION_UNSPECIFIED {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("the children don't take turns at this task"))
	}
	if !containsString(task.GetChildIds(), childID) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("child_id must be one of the task's child_ids"))
	}
	today, _, err := s.familyToday(ctx, s.ro, task.FamilyId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if dueDate != scheduling.FormatDate(today) {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("only today's turn can be swapped"))
	}
	notDue := connect.NewError(connect.CodeInvalidArgument, errors.New("task is not due on due_date"))
	spec, err := specFromSchedule(task.GetSchedule(), today)
	if err != nil || !task.GetActive() {
		return nil, notDue
	}
	if due, err := spec.IsDue(today); err != nil || !due {
		return nil, notDue
	}

	ticked := errors.New("the task is already ticked off")
	err = s.inTx(ctx, func(q querier) error {
		var n int
		if err := q.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM task_occurrences WHERE task_id = ? AND due_date = ? AND (completed_at IS NOT NULL OR claimed_at IS NOT NULL)`,
			taskID, dueDate,
		).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ticked
		}
		if childID == turnChild(task, today) {
			_, err := q.ExecContext(ctx, `DELETE FROM turn_swaps WHERE task_id = ? AND due_date = ?`, taskID, dueDate)
			return err
		}
		_, err := q.ExecContext(ctx,
			`INSERT INTO turn_swaps (task_id, due_date, child_id) VALUES (?, ?, ?)
			 ON CONFLICT (task_id, due_date) DO UPDATE SET child_id = excluded.child_id`,
			taskID, dueDate, childID)
		return err
	})
	if errors.Is(err, ticked) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, ticked)
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("swap turn: %w", err))
	}
	if err := s.setTurns(ctx, []*v1.Task{task}, task.FamilyId, today); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&v1.SwapTurnResponse{Task: task}), nil
}

// setTurns fills in whose turn it is, for tasks of one family.
func (s *Server) setTurns(ctx context.Context, tasks []*v1.Task, familyID string, today time.Time) error {
	swaps, err := s.turnSwaps(ctx, s.ro, familyID)
	if err != nil {
		return err
	}
	for _, t := range tasks {
		t.TurnChildId = turnChild(t, today)
		t.SwappedToChildId = swaps[t.GetId()][scheduling.FormatDate(today)]
	}
	return nil
}
