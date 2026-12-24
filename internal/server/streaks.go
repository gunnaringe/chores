package server

import (
	"context"
	"time"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

// computeStreaks counts, per child, the days in a row every must-do chore was
// done; see the Streak proto for the rules. children are all of one family.
//
// Worked out from the occurrences each time rather than kept as a counter:
// a late tick, an untick or a parent's backfill then changes it by itself.
// The price is that it reaches no further back than history does.
//
// Empty when the family hasn't turned streaks on.
func (s *Server) computeStreaks(ctx context.Context, children []*v1.User, today time.Time) (map[string]*v1.Streak, error) {
	familyID := children[0].GetFamilyId()
	var enabled bool
	if err := s.ro.QueryRowContext(ctx, `SELECT streaks_enabled FROM families WHERE id = ?`, familyID).Scan(&enabled); err != nil || !enabled {
		return nil, err
	}
	childFilter := ""
	if len(children) == 1 {
		childFilter = children[0].GetId()
	}
	start, err := scheduling.ParseDate(retentionCutoff(today))
	if err != nil {
		return nil, err
	}
	occurrences, err := s.expandOccurrences(ctx, familyID, childFilter, nil, start, today)
	if err != nil {
		return nil, err
	}
	since, err := s.taskSinceByFamily(ctx, familyID)
	if err != nil {
		return nil, err
	}

	type day struct{ done, missed bool }
	byChild := map[string]map[string]day{}
	for _, o := range occurrences {
		if o.GetClassification() == v1.TaskClassification_TASK_CLASSIFICATION_OPTIONAL {
			continue
		}
		// A claim counts: the child did their part, however long the parent
		// takes to look at it.
		done := o.GetCompletedAt() != nil || o.GetClaimedAt() != nil
		// A chore that can't be ticked off any more, or wasn't a must-do
		// yet, is not held against anyone.
		if !done && (o.GetClosed() || o.GetDueDate() < since[o.GetTaskId()].mandatoryFrom) {
			continue
		}
		days := byChild[o.GetChildId()]
		if days == nil {
			days = map[string]day{}
			byChild[o.GetChildId()] = days
		}
		d := days[o.GetDueDate()]
		d.done = d.done || done
		d.missed = d.missed || !done
		days[o.GetDueDate()] = d
	}

	streaks := make(map[string]*v1.Streak, len(children))
	for _, c := range children {
		days := byChild[c.GetId()]
		streak := &v1.Streak{}
		if d := days[scheduling.FormatDate(today)]; d.done && !d.missed {
			streak.Days, streak.IncludesToday = 1, true
		}
		broken := false
		for at := today.AddDate(0, 0, -1); !at.Before(start); at = at.AddDate(0, 0, -1) {
			d := days[scheduling.FormatDate(at)]
			if d.missed {
				broken = true
				break
			}
			if d.done {
				streak.Days++
			}
		}
		// Unbroken to the edge, and already going on the oldest day kept.
		streak.AtLeast = !broken && days[scheduling.FormatDate(start)].done
		streaks[c.GetId()] = streak
	}
	return streaks, nil
}
