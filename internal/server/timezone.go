package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
	// The release image (chainguard/static) has no /usr/share/zoneinfo, so
	// without the embedded copy every family time zone would fail to load
	// there and quietly fall back to UTC.
	_ "time/tzdata"

	"github.com/gunnaringe/chores/internal/scheduling"
)

// A family's day is counted in its own time zone, not the server's. Before
// this, "today" was the UTC date, so in Norway the hour or two after
// midnight still counted as yesterday: the Today tab (which uses the
// device's date) listed today's chores while earned-today summed
// yesterday's.

// validateTimeZone accepts an IANA zone name. "Local" is refused because it
// means whatever the server happens to run in, which is exactly what a
// family's setting exists to avoid.
func validateTimeZone(name string) error {
	if name == "" || name == "Local" {
		return errors.New("time_zone must be an IANA time zone name, e.g. Europe/Oslo")
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("unknown time_zone %q", name)
	}
	return nil
}

// familyLocation is the time zone familyID's days are counted in, and
// whether the family has set one. An unset or no-longer-loadable zone is
// UTC, which is how every family behaved before the setting existed.
func (s *Server) familyLocation(ctx context.Context, q querier, familyID string) (*time.Location, bool, error) {
	var name string
	err := q.QueryRowContext(ctx, `SELECT time_zone FROM families WHERE id = ?`, familyID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return time.UTC, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if name == "" {
		return time.UTC, false, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return time.UTC, false, nil
	}
	return loc, true, nil
}

// familyToday is the family's current calendar date, as the midnight
// scheduling.ParseDate would return for it, so it compares directly with
// parsed due dates.
func (s *Server) familyToday(ctx context.Context, q querier, familyID string) (time.Time, bool, error) {
	loc, set, err := s.familyLocation(ctx, q, familyID)
	if err != nil {
		return time.Time{}, false, err
	}
	today, err := scheduling.ParseDate(scheduling.FormatDate(nowUTC().In(loc)))
	return today, set, err
}
