package server

import (
	"context"
	"fmt"
	"slices"
	"time"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

// Rotation: children taking turns at a chore. Whose turn a date is is worked
// out from the schedule, counting from tasks.rotation_from, and not stored.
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
func turnFunc(t *v1.Task, spec scheduling.Spec, end time.Time) (func(childID, date string) bool, error) {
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
	return func(childID, date string) bool { return children[turns[date]%len(children)] == childID }, nil
}

// turnChild is whose turn it is on the first due date from today on.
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
	mine, err := turnFunc(t, spec, dates[0])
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
