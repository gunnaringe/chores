package server

import (
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

// setClock pins nowUTC for one test.
func setClock(t *testing.T, at time.Time) {
	t.Helper()
	real := nowUTC
	nowUTC = func() time.Time { return at }
	t.Cleanup(func() { nowUTC = real })
}

func TestUpdateFamily_TimeZone(t *testing.T) {
	s := newTestServer(t)
	ctx := withIdentity("auth0|tz-update")
	fam, err := s.CreateFamily(ctx, connect.NewRequest(&v1.CreateFamilyRequest{Name: "The Testsons", TimeZone: "Europe/Oslo"}))
	if err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}
	if got := fam.Msg.Family.TimeZone; got != "Europe/Oslo" {
		t.Fatalf("CreateFamily time_zone = %q", got)
	}
	id := fam.Msg.Family.Id

	// A rename alone, which is all a client sent before time_zone existed,
	// must leave the zone alone.
	resp, err := s.UpdateFamily(ctx, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: id, Name: "Renamed"}))
	if err != nil {
		t.Fatalf("rename: %v", err)
	}
	if f := resp.Msg.Family; f.Name != "Renamed" || f.TimeZone != "Europe/Oslo" {
		t.Fatalf("after rename: %+v", f)
	}
	resp, err = s.UpdateFamily(ctx, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: id, TimeZone: "America/New_York"}))
	if err != nil {
		t.Fatalf("set zone: %v", err)
	}
	if f := resp.Msg.Family; f.Name != "Renamed" || f.TimeZone != "America/New_York" {
		t.Fatalf("after zone change: %+v", f)
	}
	for _, bad := range []string{"Mars/Olympus", "Local"} {
		if _, err := s.UpdateFamily(ctx, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: id, TimeZone: bad})); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%q: want InvalidArgument, got %v", bad, err)
		}
	}
	if _, err := s.UpdateFamily(ctx, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: id})); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("nothing to change: want InvalidArgument, got %v", err)
	}
}

// The bug: at 00:30 in Oslo the server's "today" was still yesterday, so
// a chore ticked off on the Today tab didn't show in earned-today.
func TestChildSummary_EarnedTodayFollowsFamilyTimeZone(t *testing.T) {
	// 23:30 UTC on 9 June is 01:30 on 10 June in Oslo (summer time).
	setClock(t, time.Date(2031, 6, 9, 23, 30, 0, 0, time.UTC))
	s := newTestServer(t)
	ctx := withIdentity("auth0|tz-summary")
	fam, err := s.CreateFamily(ctx, connect.NewRequest(&v1.CreateFamilyRequest{Name: "The Testsons", TimeZone: "Europe/Oslo"}))
	if err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}
	child, err := s.CreateUser(ctx, connect.NewRequest(&v1.CreateUserRequest{FamilyId: fam.Msg.Family.Id, Name: "Kid", Role: v1.UserRole_USER_ROLE_CHILD}))
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	task, err := s.CreateTask(ctx, connect.NewRequest(&v1.CreateTaskRequest{
		FamilyId: fam.Msg.Family.Id, Title: "Dishes", Schedule: cronSchedule("0 0 * * *"),
		Price: money(100), ChildIds: []string{child.Msg.User.Id},
	}))
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	backdateTask(t, s, task.Msg.Task.Id, "2031-06-01T00:00:00Z")

	// No due date: it defaults to the family's today, the 10th.
	done, err := s.CompleteTask(ctx, connect.NewRequest(&v1.CompleteTaskRequest{TaskId: task.Msg.Task.Id, ChildId: child.Msg.User.Id}))
	if err != nil {
		t.Fatalf("CompleteTask: %v", err)
	}
	if got := done.Msg.Occurrence.DueDate; got != "2031-06-10" {
		t.Fatalf("default due date = %s, want the family's 2031-06-10", got)
	}

	resp, err := s.ListChildSummaries(ctx, connect.NewRequest(&v1.ListChildSummariesRequest{FamilyId: fam.Msg.Family.Id}))
	if err != nil {
		t.Fatalf("ListChildSummaries: %v", err)
	}
	if got := resp.Msg.TimeZone; got != "Europe/Oslo" {
		t.Errorf("time_zone = %q", got)
	}
	if got := resp.Msg.Summaries[0].EarnedToday.GetCents(); got != 100 {
		t.Errorf("earned today = %d, want 100", got)
	}

	occ, err := s.ListTaskOccurrences(ctx, connect.NewRequest(&v1.ListTaskOccurrencesRequest{FamilyId: fam.Msg.Family.Id, StartDate: "2031-06-10"}))
	if err != nil {
		t.Fatalf("ListTaskOccurrences: %v", err)
	}
	if len(occ.Msg.Occurrences) != 1 || occ.Msg.Occurrences[0].DueDate != "2031-06-10" {
		t.Errorf("occurrences ending on the family's today: %+v", occ.Msg.Occurrences)
	}
}

func TestFamilyToday_UnsetIsUTC(t *testing.T) {
	setClock(t, time.Date(2031, 6, 9, 23, 30, 0, 0, time.UTC))
	s := newTestServer(t)
	ctx := withIdentity("auth0|tz-unset")
	fam, err := s.CreateFamily(ctx, connect.NewRequest(&v1.CreateFamilyRequest{Name: "The Testsons"}))
	if err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}
	today, set, err := s.familyToday(ctx, s.ro, fam.Msg.Family.Id)
	if err != nil {
		t.Fatalf("familyToday: %v", err)
	}
	if set || scheduling.FormatDate(today) != "2031-06-09" {
		t.Fatalf("familyToday = %s (set %v), want 2031-06-09 unset", scheduling.FormatDate(today), set)
	}
}
