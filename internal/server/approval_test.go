package server

import (
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

func newApprovalFixture(t *testing.T) completionFixture {
	t.Helper()
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	yes := true
	f.update(t, func(r *v1.UpdateTaskRequest) { r.NeedsApproval = &yes })
	return f
}

func (f completionFixture) awaiting(t *testing.T) []*v1.TaskOccurrence {
	t.Helper()
	resp, err := f.s.ListTaskOccurrences(f.parent, connect.NewRequest(&v1.ListTaskOccurrencesRequest{FamilyId: f.family, AwaitingApproval: true}))
	if err != nil {
		t.Fatalf("ListTaskOccurrences: %v", err)
	}
	return resp.Msg.Occurrences
}

func (f completionFixture) wantBalance(t *testing.T, what string, want int64) {
	t.Helper()
	if got := f.balance(t); got != want {
		t.Errorf("%s: balance = %d, want %d", what, got, want)
	}
	if got := f.summary(t, f.childID); got.GetBalance().GetCents() != want || got.GetEarnedLast_7Days().GetCents() != want || got.GetEarnedToday().GetCents() != want {
		t.Errorf("%s: summary = %v, want %d throughout", what, got, want)
	}
}

func TestApproval_KioskTickWaitsAndIsPaidOnce(t *testing.T) {
	f := newApprovalFixture(t)
	today := daysFromToday(0)
	for range 2 { // a double tap changes nothing
		if err := f.complete(f.kiosk, today); err != nil {
			t.Fatal(err)
		}
	}
	f.wantBalance(t, "claimed", 0)
	got := f.awaiting(t)
	if len(got) != 1 || got[0].ClaimedAt == nil || got[0].CompletedAt != nil || !got[0].NeedsApproval {
		t.Fatalf("awaiting = %v, want one claim", got)
	}

	// The price it was ticked off at is what it pays.
	f.update(t, func(r *v1.UpdateTaskRequest) { r.Price = money(900) })
	if err := f.complete(f.parent, today); err != nil {
		t.Fatal(err)
	}
	f.wantBalance(t, "approved", 100)
	if got := f.awaiting(t); len(got) != 0 {
		t.Errorf("still awaiting after approval: %v", got)
	}
	// Tapped again by the kiosk: it stays paid, and doesn't wait again.
	if err := f.complete(f.kiosk, today); err != nil {
		t.Fatal(err)
	}
	f.wantBalance(t, "ticked again", 100)
	if got := f.awaiting(t); len(got) != 0 {
		t.Errorf("a paid chore waits again: %v", got)
	}
}

func TestApproval_DeclineClearsTheClaim(t *testing.T) {
	f := newApprovalFixture(t)
	today := daysFromToday(0)
	if err := f.complete(f.kiosk, today); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.UncompleteTask(f.parent, connect.NewRequest(&v1.UncompleteTaskRequest{TaskId: f.taskID, ChildId: f.childID, DueDate: today})); err != nil {
		t.Fatal(err)
	}
	f.wantBalance(t, "declined", 0)
	if got := f.awaiting(t); len(got) != 0 {
		t.Errorf("awaiting = %v, want none", got)
	}
}

func TestApproval_ChildLoginClaimsAndParentCompletes(t *testing.T) {
	f := newApprovalFixture(t)
	if _, err := f.s.db.Exec(`UPDATE users SET auth_subject = 'auth0|kid' WHERE id = ?`, f.childID); err != nil {
		t.Fatal(err)
	}
	if err := f.complete(withIdentity("auth0|kid"), daysFromToday(0)); err != nil {
		t.Fatal(err)
	}
	f.wantBalance(t, "child's tick", 0)
	if err := f.complete(f.parent, daysFromToday(-1)); err != nil {
		t.Fatal(err)
	}
	if got := f.balance(t); got != 100 {
		t.Errorf("a parent's own tick: balance = %d, want 100", got)
	}
	f.enableStreaks(t, true)
	wantStreak(t, "with a claim today", f.streak(t, f.childID), 2, true, false)
}

// The work was done before the chore went away, so it can still be answered.
func TestApproval_SurvivesDeletingTheChore(t *testing.T) {
	f := newApprovalFixture(t)
	today := daysFromToday(0)
	if err := f.complete(f.kiosk, today); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.DeleteTask(f.parent, connect.NewRequest(&v1.DeleteTaskRequest{TaskId: f.taskID})); err != nil {
		t.Fatal(err)
	}
	if got := f.awaiting(t); len(got) != 1 || got[0].Closed {
		t.Fatalf("awaiting = %v, want one open claim", got)
	}
	if err := f.complete(f.parent, today); err != nil {
		t.Fatal(err)
	}
	f.wantBalance(t, "approved after deletion", 100)
	if err := f.complete(f.parent, daysFromToday(-1)); codeOf(err) != connect.CodeNotFound {
		t.Errorf("another day of a deleted chore: %v, want not_found", err)
	}
}

// Clients from before the setting existed don't send it.
func TestUpdateTask_LeavesNeedsApprovalAlone(t *testing.T) {
	f := newApprovalFixture(t)
	f.update(t, func(r *v1.UpdateTaskRequest) { r.Title = "Dishes!" })
	task, err := f.s.getTask(f.parent, f.taskID)
	if err != nil || !task.NeedsApproval {
		t.Errorf("needs_approval = %v (%v), want true", task.GetNeedsApproval(), err)
	}
}

func TestApprovalMessages(t *testing.T) {
	if got, want := claimedMessage("nb", "Emma", "Oppvask", 1000)["body"], "Emma har gjort «Oppvask» (10,00). Godkjenner du?"; got != want {
		t.Errorf("claimed = %q, want %q", got, want)
	}
	if got, want := approvedMessage("", "Dishes", 1000)["body"], "“Dishes” was approved (10.00)"; got != want {
		t.Errorf("approved = %q, want %q", got, want)
	}
}
