package server

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
	"github.com/gunnaringe/chores/internal/scheduling"
)

// completionFixture is a family with one child and a task, backdated so its
// whole recent history is legitimately due, and a kiosk key to stand in for
// a caller that isn't a parent.
type completionFixture struct {
	s       *Server
	parent  context.Context
	kiosk   context.Context
	family  string
	childID string
	taskID  string
}

func newCompletionFixture(t *testing.T, schedule *v1.Schedule) completionFixture {
	t.Helper()
	s := newTestServer(t)
	ctx := withIdentity("auth0|completion-dates")
	fam, err := s.CreateFamily(ctx, connect.NewRequest(&v1.CreateFamilyRequest{Name: "The Testsons"}))
	if err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}
	child, err := s.CreateUser(ctx, connect.NewRequest(&v1.CreateUserRequest{FamilyId: fam.Msg.Family.Id, Name: "Kid", Role: v1.UserRole_USER_ROLE_CHILD}))
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	task, err := s.CreateTask(ctx, connect.NewRequest(&v1.CreateTaskRequest{
		FamilyId: fam.Msg.Family.Id, Title: "Dishes", Schedule: schedule,
		Price: money(100), ChildIds: []string{child.Msg.User.Id},
	}))
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	backdateTask(t, s, task.Msg.Task.Id, formatTime(nowUTC().AddDate(0, 0, -30)))
	dash, err := s.SetupDashboard(ctx, connect.NewRequest(&v1.SetupDashboardRequest{FamilyId: fam.Msg.Family.Id}))
	if err != nil {
		t.Fatalf("SetupDashboard: %v", err)
	}
	return completionFixture{
		s: s, parent: ctx, kiosk: dashboardTestContext(t, s, dash.Msg.DashboardKey),
		family: fam.Msg.Family.Id, childID: child.Msg.User.Id, taskID: task.Msg.Task.Id,
	}
}

func (f completionFixture) complete(ctx context.Context, date string) error {
	_, err := f.s.CompleteTask(ctx, connect.NewRequest(&v1.CompleteTaskRequest{TaskId: f.taskID, ChildId: f.childID, DueDate: date}))
	return err
}

func (f completionFixture) balance(t *testing.T) int64 {
	t.Helper()
	b, err := f.s.childBalanceCents(f.parent, f.s.ro, f.childID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	return b
}

func daysFromToday(n int) string {
	return scheduling.FormatDate(nowUTC().AddDate(0, 0, n))
}

// The bug this guards against: CompleteTask took any date, so ticking a
// chore for every day of a future year paid out for each one.
func TestCompleteTask_RefusesFutureDates(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	// No time zone set: the server counts in UTC, with one day of slack for
	// a family east of UTC.
	if err := f.complete(f.parent, daysFromToday(1)); err != nil {
		t.Fatalf("tomorrow (UTC) with no time zone set should be allowed: %v", err)
	}
	for _, ctx := range []context.Context{f.parent, f.kiosk} {
		if err := f.complete(ctx, daysFromToday(2)); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("two days ahead: want InvalidArgument, got %v", err)
		}
		if err := f.complete(ctx, "2099-01-01"); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("2099: want InvalidArgument, got %v", err)
		}
	}
	if got := f.balance(t); got != 100 {
		t.Fatalf("balance = %d, want 100 (only the one allowed completion)", got)
	}

	// With the zone set, there's no slack left to give.
	if _, err := f.s.UpdateFamily(f.parent, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: f.family, TimeZone: "UTC"})); err != nil {
		t.Fatalf("UpdateFamily: %v", err)
	}
	if err := f.complete(f.parent, daysFromToday(1)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("tomorrow with the zone set: want InvalidArgument, got %v", err)
	}
}

func TestCompleteTask_OnlyParentsReachPastYesterday(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	for _, d := range []int{0, -1} {
		if err := f.complete(f.kiosk, daysFromToday(d)); err != nil {
			t.Errorf("kiosk, %d days: %v", d, err)
		}
	}
	if err := f.complete(f.kiosk, daysFromToday(-2)); codeOf(err) != connect.CodePermissionDenied {
		t.Errorf("kiosk, two days back: want PermissionDenied, got %v", err)
	}
	if _, err := f.s.UncompleteTask(f.kiosk, connect.NewRequest(&v1.UncompleteTaskRequest{
		TaskId: f.taskID, ChildId: f.childID, DueDate: daysFromToday(-5),
	})); codeOf(err) != connect.CodePermissionDenied {
		t.Errorf("kiosk uncompleting five days back: want PermissionDenied, got %v", err)
	}
	if err := f.complete(f.parent, daysFromToday(-10)); err != nil {
		t.Errorf("parent backfilling ten days back: %v", err)
	}
}

func TestCompleteTask_RefusesDatesTheTaskIsNotDue(t *testing.T) {
	// Due on the 1st of each month only.
	f := newCompletionFixture(t, cronSchedule("0 0 1 * *"))
	today := nowUTC()
	notFirst := today
	if notFirst.Day() == 1 {
		notFirst = notFirst.AddDate(0, 0, -1)
	}
	if err := f.complete(f.parent, scheduling.FormatDate(notFirst)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a day the schedule doesn't match: want InvalidArgument, got %v", err)
	}
	first := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	if err := f.complete(f.parent, scheduling.FormatDate(first)); err != nil {
		t.Errorf("the 1st: %v", err)
	}
	// Before the task existed.
	if err := f.complete(f.parent, daysFromToday(-40)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("before the task was created: want InvalidArgument, got %v", err)
	}
}

func TestCompleteTask_RefusesPausedTaskButKeepsStoredOccurrences(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	yesterday := daysFromToday(-1)
	if err := f.complete(f.parent, yesterday); err != nil {
		t.Fatalf("complete yesterday: %v", err)
	}
	if _, err := f.s.UncompleteTask(f.parent, connect.NewRequest(&v1.UncompleteTaskRequest{TaskId: f.taskID, ChildId: f.childID, DueDate: yesterday})); err != nil {
		t.Fatalf("uncomplete: %v", err)
	}
	task, err := f.s.getTask(f.parent, f.taskID)
	if err != nil {
		t.Fatalf("getTask: %v", err)
	}
	if _, err := f.s.UpdateTask(f.parent, connect.NewRequest(&v1.UpdateTaskRequest{
		TaskId: f.taskID, Title: task.Title, Schedule: task.Schedule, Price: task.Price,
		ChildIds: task.ChildIds, Active: false,
	})); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := f.complete(f.parent, daysFromToday(0)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("paused task, today: want InvalidArgument, got %v", err)
	}
	// Yesterday's row is stored, so it's a real occurrence the parent can
	// still put right, pause or not.
	if err := f.complete(f.parent, yesterday); err != nil {
		t.Errorf("paused task, stored occurrence: %v", err)
	}
}
