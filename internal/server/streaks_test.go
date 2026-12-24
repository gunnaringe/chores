package server

import (
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

func (f completionFixture) streak(t *testing.T, childID string) *v1.Streak {
	t.Helper()
	return f.summary(t, childID).GetStreak()
}

func newStreakFixture(t *testing.T) completionFixture {
	t.Helper()
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	f.enableStreaks(t, true)
	return f
}

func (f completionFixture) enableStreaks(t *testing.T, on bool) {
	t.Helper()
	resp, err := f.s.UpdateFamily(f.parent, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: f.family, StreaksEnabled: &on}))
	if err != nil {
		t.Fatalf("UpdateFamily: %v", err)
	}
	if got := resp.Msg.Family; got.StreaksEnabled != on || got.Name != "The Testsons" {
		t.Fatalf("after setting streaks_enabled=%v: %v", on, got)
	}
}

func (f completionFixture) mustComplete(t *testing.T, days ...int) {
	t.Helper()
	for _, d := range days {
		if err := f.complete(f.parent, daysFromToday(d)); err != nil {
			t.Fatalf("complete day %d: %v", d, err)
		}
	}
}

func (f completionFixture) update(t *testing.T, change func(*v1.UpdateTaskRequest)) {
	t.Helper()
	req := &v1.UpdateTaskRequest{
		TaskId: f.taskID, Title: "Dishes", Schedule: cronSchedule("0 0 * * *"),
		Price: money(100), ChildIds: []string{f.childID}, Active: true,
	}
	change(req)
	if _, err := f.s.UpdateTask(f.parent, connect.NewRequest(req)); err != nil {
		t.Fatalf("UpdateTask: %v", err)
	}
}

func wantStreak(t *testing.T, what string, got *v1.Streak, days int32, today, atLeast bool) {
	t.Helper()
	if got.GetDays() != days || got.GetIncludesToday() != today || got.GetAtLeast() != atLeast {
		t.Errorf("%s: streak = %v, want days=%d today=%v atLeast=%v", what, got, days, today, atLeast)
	}
}

func TestStreak_CountsDaysAndIsMendedByCatchingUp(t *testing.T) {
	f := newStreakFixture(t)
	wantStreak(t, "nothing done", f.streak(t, f.childID), 0, false, false)
	f.mustComplete(t, -4, -3, -2)
	wantStreak(t, "yesterday missed", f.streak(t, f.childID), 0, false, false)
	f.mustComplete(t, -1)
	wantStreak(t, "caught up", f.streak(t, f.childID), 4, false, false)
	f.mustComplete(t, 0)
	wantStreak(t, "today done", f.streak(t, f.childID), 5, true, false)
}

func TestStreak_DaysWithoutMustDosAndOptionalChores(t *testing.T) {
	f := newStreakFixture(t)
	f.mustComplete(t, -3, -1)
	f.update(t, func(r *v1.UpdateTaskRequest) { r.Classification = v1.TaskClassification_TASK_CLASSIFICATION_OPTIONAL })
	wantStreak(t, "can-do", f.streak(t, f.childID), 0, false, false)
	// Now a must-do: the day missed while it was a can-do is just skipped.
	f.update(t, func(r *v1.UpdateTaskRequest) {})
	wantStreak(t, "must-do again", f.streak(t, f.childID), 2, false, false)
}

func TestStreak_ReachesTheEdgeOfHistory(t *testing.T) {
	f := newStreakFixture(t)
	backdateTask(t, f.s, f.taskID, formatTime(nowUTC().AddDate(0, 0, -100)))
	for d := -retentionDays; d < 0; d++ {
		f.mustComplete(t, d)
	}
	wantStreak(t, "unbroken", f.streak(t, f.childID), retentionDays, false, true)
}

// Handing a chore to another child must neither break their streak nor let
// them be paid for days it wasn't theirs.
func TestStreak_ChoreHandedToAnotherChild(t *testing.T) {
	f := newStreakFixture(t)
	sib, err := f.s.CreateUser(f.parent, connect.NewRequest(&v1.CreateUserRequest{FamilyId: f.family, Name: "Sib", Role: v1.UserRole_USER_ROLE_CHILD}))
	if err != nil {
		t.Fatal(err)
	}
	sibID := sib.Msg.User.Id
	own, err := f.s.CreateTask(f.parent, connect.NewRequest(&v1.CreateTaskRequest{
		FamilyId: f.family, Title: "Own", Schedule: cronSchedule("0 0 * * *"), Price: money(100), ChildIds: []string{sibID},
	}))
	if err != nil {
		t.Fatal(err)
	}
	backdateTask(t, f.s, own.Msg.Task.Id, formatTime(nowUTC().AddDate(0, 0, -3)))
	mine := f
	mine.taskID, mine.childID = own.Msg.Task.Id, sibID
	mine.mustComplete(t, -3, -2, -1)
	f.mustComplete(t, -1)

	f.update(t, func(r *v1.UpdateTaskRequest) { r.ChildIds = []string{f.childID, sibID} })
	wantStreak(t, "sibling", f.streak(t, sibID), 3, false, false)
	wantStreak(t, "first child", f.streak(t, f.childID), 1, false, false)

	given := f
	given.childID = sibID
	if err := given.complete(f.parent, daysFromToday(-1)); codeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("completing yesterday for a child assigned today: %v, want invalid_argument", err)
	}
	if err := given.complete(f.parent, daysFromToday(0)); err != nil {
		t.Errorf("completing today: %v", err)
	}
}

func TestStreak_FamilyOption(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	f.mustComplete(t, -2, -1)
	if got := f.streak(t, f.childID); got != nil {
		t.Errorf("off by default: streak = %v, want none", got)
	}
	f.enableStreaks(t, true)
	wantStreak(t, "turned on", f.streak(t, f.childID), 2, false, false)
	// Another setting changed on its own leaves it on.
	if _, err := f.s.UpdateFamily(f.parent, connect.NewRequest(&v1.UpdateFamilyRequest{FamilyId: f.family, Name: "The Testsons"})); err != nil {
		t.Fatal(err)
	}
	wantStreak(t, "after a rename", f.streak(t, f.childID), 2, false, false)
	f.enableStreaks(t, false)
	if got := f.streak(t, f.childID); got != nil {
		t.Errorf("turned off: streak = %v, want none", got)
	}
}
