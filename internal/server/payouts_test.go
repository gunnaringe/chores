package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

func TestDeletePayout_RestoresBalance(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	for _, d := range []int{0, -1, -2} {
		if err := f.complete(f.parent, daysFromToday(d)); err != nil {
			t.Fatalf("complete: %v", err)
		}
	}
	payout, err := f.s.CreatePayout(f.parent, connect.NewRequest(&v1.CreatePayoutRequest{ChildId: f.childID, Amount: money(250)}))
	if err != nil {
		t.Fatalf("CreatePayout: %v", err)
	}
	if got := f.balance(t); got != 50 {
		t.Fatalf("balance after payout = %d, want 50", got)
	}

	// Someone else's family can't touch it, nor can the kiosk.
	other := withIdentity("auth0|payout-outsider")
	if _, err := f.s.CreateFamily(other, connect.NewRequest(&v1.CreateFamilyRequest{Name: "Others"})); err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}
	for name, ctx := range map[string]context.Context{"outsider": other, "kiosk": f.kiosk} {
		_, err := f.s.DeletePayout(ctx, connect.NewRequest(&v1.DeletePayoutRequest{PayoutId: payout.Msg.Payout.Id}))
		if codeOf(err) != connect.CodePermissionDenied {
			t.Errorf("%s: want PermissionDenied, got %v", name, err)
		}
	}

	if _, err := f.s.DeletePayout(f.parent, connect.NewRequest(&v1.DeletePayoutRequest{PayoutId: payout.Msg.Payout.Id})); err != nil {
		t.Fatalf("DeletePayout: %v", err)
	}
	if got := f.balance(t); got != 300 {
		t.Fatalf("balance after undo = %d, want 300", got)
	}
	if _, err := f.s.DeletePayout(f.parent, connect.NewRequest(&v1.DeletePayoutRequest{PayoutId: payout.Msg.Payout.Id})); codeOf(err) != connect.CodeNotFound {
		t.Errorf("deleting twice: want NotFound, got %v", err)
	}
}
