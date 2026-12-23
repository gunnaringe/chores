package server

import (
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

// Every child's figures come out of the same few queries, so check that
// they land on the right child: one with recent, older and purged earnings
// and a payout, one with a little of its own, and one with nothing at all.
func TestListChildSummaries_KeepsChildrenApart(t *testing.T) {
	f := newHistoryFixture(t, "auth0|summaries")
	busy := f.childID
	newChild := func(name string) string {
		t.Helper()
		resp, err := f.s.CreateUser(f.ctx, connect.NewRequest(&v1.CreateUserRequest{
			FamilyId: f.familyID, Name: name, Role: v1.UserRole_USER_ROLE_CHILD,
		}))
		if err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
		return resp.Msg.User.Id
	}
	little, idle := newChild("Little"), newChild("Idle")

	earn := func(child, task string, daysAgo int, cents int64, completed bool) {
		t.Helper()
		at := nowUTC().AddDate(0, 0, -daysAgo)
		var completedAt any
		if completed {
			completedAt = formatTime(at)
		}
		if _, err := f.s.db.Exec(`INSERT INTO task_occurrences (id, task_id, child_id, family_id, due_date, amount_cents, completed_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, newID(), task, child, f.familyID, at.Format("2006-01-02"), cents, completedAt); err != nil {
			t.Fatalf("insert occurrence: %v", err)
		}
	}
	earn(busy, "a", 0, 100, true)
	earn(busy, "b", 0, 999, false) // due, never done: must not count
	earn(busy, "a", 30, 20, true)
	earn(little, "a", 0, 7, true)
	if _, err := f.s.db.Exec(`INSERT INTO child_ledger (child_id, carried_earned_cents) VALUES (?, 5000)`, busy); err != nil {
		t.Fatalf("insert ledger: %v", err)
	}
	if _, err := f.s.CreatePayout(f.ctx, connect.NewRequest(&v1.CreatePayoutRequest{ChildId: busy, Amount: money(120)})); err != nil {
		t.Fatalf("CreatePayout: %v", err)
	}

	resp, err := f.s.ListChildSummaries(f.ctx, connect.NewRequest(&v1.ListChildSummariesRequest{FamilyId: f.familyID}))
	if err != nil {
		t.Fatalf("ListChildSummaries: %v", err)
	}
	type figures struct{ today, week, last7, earned, paid, balance int64 }
	want := map[string]figures{
		busy:   {100, 100, 100, 5120, 120, 5000},
		little: {7, 7, 7, 7, 0, 7},
		idle:   {},
	}
	if len(resp.Msg.Summaries) != len(want) {
		t.Fatalf("got %d summaries, want %d", len(resp.Msg.Summaries), len(want))
	}
	for _, s := range resp.Msg.Summaries {
		got := figures{
			s.EarnedToday.Cents, s.EarnedThisWeek.Cents, s.EarnedLast_7Days.Cents,
			s.TotalEarned.Cents, s.TotalPaidOut.Cents, s.Balance.Cents,
		}
		if got != want[s.Child.Id] {
			t.Errorf("%s: got %+v, want %+v", s.Child.Name, got, want[s.Child.Id])
		}
		if hasPayout := s.LastPayoutAt != nil; hasPayout != (s.Child.Id == busy) {
			t.Errorf("%s: last payout set = %v", s.Child.Name, hasPayout)
		}

		// GetChildSummary shares the code but is its own RPC.
		one, err := f.s.GetChildSummary(f.ctx, connect.NewRequest(&v1.GetChildSummaryRequest{ChildId: s.Child.Id}))
		if err != nil {
			t.Fatalf("GetChildSummary: %v", err)
		}
		if one.Msg.Summary.Balance.Cents != s.Balance.Cents {
			t.Errorf("%s: GetChildSummary balance %d, list says %d", s.Child.Name, one.Msg.Summary.Balance.Cents, s.Balance.Cents)
		}
	}
}
