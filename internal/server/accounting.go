package server

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

// mondayOfWeek returns the calendar date (midnight, t's own location) of
// the Monday on or before t — the Monday-first week boundary the UI shows
// elsewhere, as opposed to a rolling 7-day window.
func mondayOfWeek(t time.Time) time.Time {
	t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	daysSinceMonday := (int(t.Weekday()) + 6) % 7 // Mon=0 .. Sun=6
	return t.AddDate(0, 0, -daysSinceMonday)
}

// earnedClause sums a child's earnings over whatever extra condition the
// caller adds. The completed_at IS NOT NULL filter is not optional and not
// a detail: task_occurrences holds rows for chores that were due and never
// done, and those carry an amount too. Summing without it credits every
// child for work nobody did. It also matches the partial indexes in
// schema.sql, so each of these is answered from an index alone.
const earnedClause = `SELECT COALESCE(SUM(amount_cents), 0) FROM task_occurrences
	WHERE child_id = ? AND completed_at IS NOT NULL`

// childBalanceCents is what the child is currently owed: everything they
// have earned, plus bonuses and minus deductions, less everything already
// paid out. Takes a querier so a payout
// can read it inside the same transaction that records against it.
func (s *Server) childBalanceCents(ctx context.Context, q querier, childID string) (int64, error) {
	earned, err := s.totalEarnedCents(ctx, q, childID)
	if err != nil {
		return 0, err
	}
	var paidOut sql.NullInt64
	if err := q.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(amount_cents), 0) FROM payouts WHERE child_id = ?`, childID,
	).Scan(&paidOut); err != nil {
		return 0, err
	}
	var adjusted int64
	if err := q.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(amount_cents), 0) FROM adjustments WHERE child_id = ?`, childID,
	).Scan(&adjusted); err != nil {
		return 0, err
	}
	return earned + adjusted - paidOut.Int64, nil
}

// totalEarnedCents is everything a child has ever earned: what their
// remaining occurrence rows add up to, plus what was rolled into the ledger
// when older rows were purged.
//
// Deliberately not bounded by the retention window. The two terms move in
// opposite directions across a purge and their sum is invariant, so this is
// correct whether a purge ran a moment ago or has never run at all —
// retention becomes a storage concern rather than an accounting one.
func (s *Server) totalEarnedCents(ctx context.Context, q querier, childID string) (int64, error) {
	var earned sql.NullInt64
	if err := q.QueryRowContext(ctx, earnedClause, childID).Scan(&earned); err != nil {
		return 0, err
	}
	carried, err := s.carriedEarnedCents(ctx, q, childID)
	if err != nil {
		return 0, err
	}
	return earned.Int64 + carried, nil
}

// computeSummaries builds the summaries for children, in the same order.
// familyToday is the family's current date (see familyToday), so
// earned-today and this-week follow the family's day rather than UTC's.
//
// One query per source covers every child, however many there are: this runs
// on every refresh of every open page and kiosk. The two occurrence queries
// stay separate because each has its own index
// (idx_occurrences_earned_by_completed, idx_occurrences_earned_by_due):
// merged, the figures bounded by due date would be computed by reading the
// child's whole history from the table.
func (s *Server) computeSummaries(ctx context.Context, children []*v1.User, familyToday time.Time) ([]*v1.ChildSummary, error) {
	if len(children) == 0 {
		return nil, nil
	}
	type figures struct {
		earned, last7Days, today, thisWeek, carried, adjusted, paidOut int64
		lastPayoutAt                                                   sql.NullString
	}
	byChild := make(map[string]*figures, len(children))
	ids := make([]any, len(children))
	for i, c := range children {
		byChild[c.Id] = &figures{}
		ids[i] = c.Id
	}
	in := `child_id IN (?` + strings.Repeat(", ?", len(ids)-1) + `)`

	// each calls scan for every row of a query. scan reads the child_id
	// itself, since it decides which child's figures the rest belong to.
	each := func(scan func(rows *sql.Rows) error, query string, args ...any) error {
		rows, err := s.ro.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	var id string

	// Everything still in task_occurrences, and the last 7 days of it. That
	// window is measured on completion timestamps, so it is the same rolling
	// window in every time zone.
	var earned, last7Days int64
	if err := each(func(rows *sql.Rows) error {
		if err := rows.Scan(&id, &earned, &last7Days); err != nil {
			return err
		}
		byChild[id].earned, byChild[id].last7Days = earned, last7Days
		return nil
	}, `SELECT child_id, SUM(amount_cents), SUM(CASE WHEN completed_at >= ? THEN amount_cents ELSE 0 END)
		FROM task_occurrences WHERE `+in+` AND completed_at IS NOT NULL GROUP BY child_id`,
		append([]any{formatTime(nowUTC().AddDate(0, 0, -7))}, ids...)...,
	); err != nil {
		return nil, err
	}

	var today, thisWeek int64
	if err := each(func(rows *sql.Rows) error {
		if err := rows.Scan(&id, &today, &thisWeek); err != nil {
			return err
		}
		byChild[id].today, byChild[id].thisWeek = today, thisWeek
		return nil
	}, `SELECT child_id, SUM(CASE WHEN due_date = ? THEN amount_cents ELSE 0 END), SUM(amount_cents)
		FROM task_occurrences WHERE `+in+` AND completed_at IS NOT NULL AND due_date >= ? GROUP BY child_id`,
		append(append([]any{scheduling.FormatDate(familyToday)}, ids...), scheduling.FormatDate(mondayOfWeek(familyToday)))...,
	); err != nil {
		return nil, err
	}

	// What was carried forward when older occurrences were purged. Only the
	// total needs it: the windows above never reach that far back.
	if err := each(func(rows *sql.Rows) error {
		var carried int64
		if err := rows.Scan(&id, &carried); err != nil {
			return err
		}
		byChild[id].carried = carried
		return nil
	}, `SELECT child_id, carried_earned_cents FROM child_ledger WHERE `+in, ids...); err != nil {
		return nil, err
	}

	if err := each(func(rows *sql.Rows) error {
		var paidOut int64
		var last sql.NullString
		if err := rows.Scan(&id, &paidOut, &last); err != nil {
			return err
		}
		byChild[id].paidOut, byChild[id].lastPayoutAt = paidOut, last
		return nil
	}, `SELECT child_id, SUM(amount_cents), MAX(created_at) FROM payouts WHERE `+in+` GROUP BY child_id`, ids...); err != nil {
		return nil, err
	}

	if err := each(func(rows *sql.Rows) error {
		var adjusted int64
		if err := rows.Scan(&id, &adjusted); err != nil {
			return err
		}
		byChild[id].adjusted = adjusted
		return nil
	}, `SELECT child_id, SUM(amount_cents) FROM adjustments WHERE `+in+` GROUP BY child_id`, ids...); err != nil {
		return nil, err
	}

	goals := make(map[string]*v1.SavingsGoal)
	if err := each(func(rows *sql.Rows) error {
		var title string
		var amount int64
		if err := rows.Scan(&id, &title, &amount); err != nil {
			return err
		}
		goals[id] = &v1.SavingsGoal{Title: title, Amount: money(amount)}
		return nil
	}, `SELECT child_id, title, amount_cents FROM savings_goals WHERE `+in, ids...); err != nil {
		return nil, err
	}

	streaks, err := s.computeStreaks(ctx, children, familyToday)
	if err != nil {
		return nil, err
	}

	summaries := make([]*v1.ChildSummary, 0, len(children))
	for _, child := range children {
		f := byChild[child.Id]
		totalEarned := f.earned + f.carried
		summary := &v1.ChildSummary{
			Child:            child,
			EarnedLast_7Days: money(f.last7Days),
			EarnedToday:      money(f.today),
			EarnedThisWeek:   money(f.thisWeek),
			TotalEarned:      money(totalEarned),
			TotalPaidOut:     money(f.paidOut),
			TotalAdjustments: money(f.adjusted),
			Balance:          money(totalEarned + f.adjusted - f.paidOut),
			Goal:             goals[child.Id],
			Streak:           streaks[child.Id],
		}
		if f.lastPayoutAt.Valid {
			t, err := parseTime(f.lastPayoutAt.String)
			if err != nil {
				return nil, err
			}
			summary.LastPayoutAt = timestampPB(t)
		}
		summaries = append(summaries, summary)
	}
	return summaries, nil
}

func (s *Server) getUser(ctx context.Context, userID string) (*v1.User, error) {
	row := s.ro.QueryRowContext(ctx,
		`SELECT id, family_id, name, role, created_at, email, auth_subject FROM users WHERE id = ?`,
		userID,
	)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("user not found"))
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return u, nil
}

func (s *Server) GetChildSummary(ctx context.Context, req *connect.Request[v1.GetChildSummaryRequest]) (*connect.Response[v1.GetChildSummaryResponse], error) {
	childID := req.Msg.GetChildId()
	if childID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("child_id is required"))
	}
	child, err := s.getUser(ctx, childID)
	if err != nil {
		return nil, err
	}
	if err := s.requireMembership(ctx, child.FamilyId); err != nil {
		return nil, err
	}
	if err := s.requireSelfOrParent(ctx, child.FamilyId, childID); err != nil {
		return nil, err
	}
	today, _, err := s.familyToday(ctx, s.ro, child.FamilyId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	summaries, err := s.computeSummaries(ctx, []*v1.User{child}, today)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&v1.GetChildSummaryResponse{Summary: summaries[0]}), nil
}

func (s *Server) ListChildSummaries(ctx context.Context, req *connect.Request[v1.ListChildSummariesRequest]) (*connect.Response[v1.ListChildSummariesResponse], error) {
	familyID := s.resolvedFamilyID(ctx, req.Msg.GetFamilyId())
	if familyID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("family_id is required"))
	}
	if !s.authorizedForDashboard(ctx, familyID) {
		if err := s.requireMembership(ctx, familyID); err != nil {
			return nil, err
		}
	}
	childFilter, err := s.selfFilterForChild(ctx, familyID, "")
	if err != nil {
		return nil, err
	}
	query := `SELECT id, family_id, name, role, created_at, email, auth_subject FROM users WHERE family_id = ? AND role = 'child'`
	args := []any{familyID}
	if childFilter != "" {
		query += ` AND id = ?`
		args = append(args, childFilter)
	}
	query += ` ORDER BY created_at`

	rows, err := s.ro.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	defer rows.Close()

	var children []*v1.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		if _, ok := dashboardFamilyFromContext(ctx); ok {
			// The kiosk shows names and balances; a leaked dashboard key
			// shouldn't also hand out the children's login emails.
			u.Email = ""
		}
		children = append(children, u)
	}
	if err := rows.Err(); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	loc, tzSet, err := s.familyLocation(ctx, s.ro, familyID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	today, err := scheduling.ParseDate(scheduling.FormatDate(nowUTC().In(loc)))
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	summaries, err := s.computeSummaries(ctx, children, today)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	timeZone := ""
	if tzSet {
		timeZone = loc.String()
	}
	return connect.NewResponse(&v1.ListChildSummariesResponse{Summaries: summaries, TimeZone: timeZone}), nil
}
