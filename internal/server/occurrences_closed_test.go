package server

import (
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

// closed has to agree with CompleteTask: the Today tab and the kiosk offer a
// tick for everything from yesterday that isn't closed.
func TestListTaskOccurrences_ClosedMatchesCompleteTask(t *testing.T) {
	for name, c := range map[string]struct {
		change func(t *testing.T, f completionFixture)
		closed bool
	}{
		"unchanged": {func(*testing.T, completionFixture) {}, false},
		"deleted": {func(t *testing.T, f completionFixture) {
			if _, err := f.s.DeleteTask(f.parent, connect.NewRequest(&v1.DeleteTaskRequest{TaskId: f.taskID})); err != nil {
				t.Fatalf("DeleteTask: %v", err)
			}
		}, true},
		"moved to a sibling": {func(t *testing.T, f completionFixture) {
			sibling, err := f.s.CreateUser(f.parent, connect.NewRequest(&v1.CreateUserRequest{FamilyId: f.family, Name: "Sib", Role: v1.UserRole_USER_ROLE_CHILD}))
			if err != nil {
				t.Fatalf("CreateUser: %v", err)
			}
			if _, err := f.s.UpdateTask(f.parent, connect.NewRequest(&v1.UpdateTaskRequest{
				TaskId: f.taskID, Title: "Dishes", Schedule: cronSchedule("0 0 * * *"),
				Price: money(100), ChildIds: []string{sibling.Msg.User.Id}, Active: true,
			})); err != nil {
				t.Fatalf("UpdateTask: %v", err)
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
			c.change(t, f)
			yesterday := daysFromToday(-1)
			resp, err := f.s.ListTaskOccurrences(f.kiosk, connect.NewRequest(&v1.ListTaskOccurrencesRequest{StartDate: yesterday, EndDate: yesterday}))
			if err != nil {
				t.Fatalf("ListTaskOccurrences: %v", err)
			}
			found := false
			for _, o := range resp.Msg.Occurrences {
				if o.ChildId != f.childID {
					continue
				}
				found = true
				if o.Closed != c.closed {
					t.Errorf("closed = %v, want %v", o.Closed, c.closed)
				}
			}
			if !found {
				t.Fatal("yesterday's occurrence is missing from history")
			}
			if refused := f.complete(f.kiosk, yesterday) != nil; refused != c.closed {
				t.Errorf("CompleteTask refused = %v, want %v", refused, c.closed)
			}
		})
	}
}
