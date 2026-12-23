package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

func (f completionFixture) setGoal(ctx context.Context, childID, title string, cents int64) error {
	_, err := f.s.SetSavingsGoal(ctx, connect.NewRequest(&v1.SetSavingsGoalRequest{ChildId: childID, Title: title, Amount: money(cents)}))
	return err
}

func (f completionFixture) deleteGoal(ctx context.Context, childID string) error {
	_, err := f.s.DeleteSavingsGoal(ctx, connect.NewRequest(&v1.DeleteSavingsGoalRequest{ChildId: childID}))
	return err
}

func (f completionFixture) summary(t *testing.T, childID string) *v1.ChildSummary {
	t.Helper()
	resp, err := f.s.ListChildSummaries(f.parent, connect.NewRequest(&v1.ListChildSummariesRequest{FamilyId: f.family}))
	if err != nil {
		t.Fatalf("ListChildSummaries: %v", err)
	}
	for _, s := range resp.Msg.Summaries {
		if s.Child.Id == childID {
			return s
		}
	}
	t.Fatalf("no summary for %s", childID)
	return nil
}

func TestSavingsGoal_SetReplaceAndRemove(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	f.mustAdjust(t, 700, "")
	if g := f.summary(t, f.childID).Goal; g != nil {
		t.Fatalf("goal before one is set: %v", g)
	}
	for _, c := range []struct {
		title string
		cents int64
	}{{"Lego", 40000}, {"  Bike ", 90000}} {
		if err := f.setGoal(f.parent, f.childID, c.title, c.cents); err != nil {
			t.Fatalf("SetSavingsGoal(%q): %v", c.title, err)
		}
	}
	s := f.summary(t, f.childID)
	if s.Goal.GetTitle() != "Bike" || s.Goal.GetAmount().GetCents() != 90000 {
		t.Errorf("goal = %v, want the second one", s.Goal)
	}
	if s.Balance.Cents != 700 {
		t.Errorf("a goal moved the balance to %d", s.Balance.Cents)
	}
	for range 2 { // removing one that's already gone is fine
		if err := f.deleteGoal(f.parent, f.childID); err != nil {
			t.Fatalf("DeleteSavingsGoal: %v", err)
		}
	}
	if g := f.summary(t, f.childID).Goal; g != nil {
		t.Errorf("goal after removing it: %v", g)
	}
}

func TestSavingsGoal_Refusals(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	for name, c := range map[string]struct {
		title string
		cents int64
	}{
		"no title": {"  ", 100}, "zero": {"x", 0}, "negative": {"x", -1}, "too large": {"x", maxAdjustmentCents + 1},
	} {
		if err := f.setGoal(f.parent, f.childID, c.title, c.cents); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: want InvalidArgument, got %v", name, err)
		}
	}
	if g := f.summary(t, f.childID).Goal; g != nil {
		t.Errorf("a refused goal was stored: %v", g)
	}
}

func TestSavingsGoal_WhoMayChangeIt(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	sibling, err := f.s.CreateUser(f.parent, connect.NewRequest(&v1.CreateUserRequest{FamilyId: f.family, Name: "Sib", Role: v1.UserRole_USER_ROLE_CHILD}))
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	siblingID := sibling.Msg.User.Id
	if _, err := f.s.db.Exec(`UPDATE users SET auth_subject = 'auth0|goal-child' WHERE id = ?`, f.childID); err != nil {
		t.Fatal(err)
	}
	child := withIdentity("auth0|goal-child")
	outsider := withIdentity("auth0|goal-outsider")
	if _, err := f.s.CreateFamily(outsider, connect.NewRequest(&v1.CreateFamilyRequest{Name: "Others"})); err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}

	if err := f.setGoal(child, f.childID, "Lego", 100); err != nil {
		t.Errorf("a child can't set their own goal: %v", err)
	}
	if err := f.setGoal(f.parent, siblingID, "Bike", 100); err != nil {
		t.Errorf("a parent can't set a child's goal: %v", err)
	}
	for name, c := range map[string]struct {
		ctx     context.Context
		childID string
	}{
		"a sibling": {child, siblingID}, "an outsider": {outsider, f.childID}, "the kiosk": {f.kiosk, f.childID},
	} {
		if err := f.setGoal(c.ctx, c.childID, "Mine now", 5); err == nil {
			t.Errorf("%s could set the goal", name)
		}
		if err := f.deleteGoal(c.ctx, c.childID); err == nil {
			t.Errorf("%s could remove the goal", name)
		}
	}
	if a, b := f.summary(t, f.childID).Goal.GetTitle(), f.summary(t, siblingID).Goal.GetTitle(); a != "Lego" || b != "Bike" {
		t.Errorf("goals = %q, %q", a, b)
	}
	if err := f.deleteGoal(child, f.childID); err != nil {
		t.Errorf("a child can't remove their own goal: %v", err)
	}
}
