package server

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

func (f completionFixture) adjust(ctx context.Context, cents int64, note string) (*v1.Adjustment, error) {
	resp, err := f.s.CreateAdjustment(ctx, connect.NewRequest(&v1.CreateAdjustmentRequest{ChildId: f.childID, Amount: money(cents), Note: note}))
	if err != nil {
		return nil, err
	}
	return resp.Msg.Adjustment, nil
}

func (f completionFixture) undoAdjustment(ctx context.Context, id string) error {
	_, err := f.s.DeleteAdjustment(ctx, connect.NewRequest(&v1.DeleteAdjustmentRequest{AdjustmentId: id}))
	return err
}

func (f completionFixture) mustAdjust(t *testing.T, cents int64, note string) *v1.Adjustment {
	t.Helper()
	a, err := f.adjust(f.parent, cents, note)
	if err != nil {
		t.Fatalf("CreateAdjustment(%d): %v", cents, err)
	}
	return a
}

func TestAdjustments_MoveTheBalanceButNotTheEarnings(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	if err := f.complete(f.parent, daysFromToday(0)); err != nil { // earns 100
		t.Fatalf("complete: %v", err)
	}
	f.mustAdjust(t, 500, "")
	f.mustAdjust(t, -150, "  Broke a window  ")

	resp, err := f.s.ListChildSummaries(f.parent, connect.NewRequest(&v1.ListChildSummariesRequest{FamilyId: f.family}))
	if err != nil {
		t.Fatalf("ListChildSummaries: %v", err)
	}
	s := resp.Msg.Summaries[0]
	if s.Balance.Cents != 450 || s.TotalAdjustments.Cents != 350 {
		t.Errorf("balance %d, adjustments %d; want 450, 350", s.Balance.Cents, s.TotalAdjustments.Cents)
	}
	if s.EarnedToday.Cents != 100 || s.EarnedThisWeek.Cents != 100 || s.TotalEarned.Cents != 100 {
		t.Errorf("earned figures include adjustments: %v", s)
	}
	// What CreatePayout checks against is computed separately; it must agree.
	if got := f.balance(t); got != s.Balance.Cents {
		t.Errorf("childBalanceCents = %d, summary says %d", got, s.Balance.Cents)
	}
	if _, err := f.s.CreatePayout(f.parent, connect.NewRequest(&v1.CreatePayoutRequest{ChildId: f.childID, FullPayout: true})); err != nil {
		t.Fatalf("CreatePayout: %v", err)
	}
	if got := f.balance(t); got != 0 {
		t.Errorf("balance after a full payout = %d, want 0", got)
	}

	list, err := f.s.ListAdjustments(f.parent, connect.NewRequest(&v1.ListAdjustmentsRequest{FamilyId: f.family}))
	if err != nil {
		t.Fatalf("ListAdjustments: %v", err)
	}
	var note string
	for _, a := range list.Msg.Adjustments {
		if a.Amount.Cents == -150 {
			note = a.Note
		}
	}
	if len(list.Msg.Adjustments) != 2 || note != "Broke a window" {
		t.Errorf("listed %v", list.Msg.Adjustments)
	}
}

func TestCreateAdjustment_Refusals(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	f.mustAdjust(t, 100, "")
	for name, c := range map[string]struct {
		cents int64
		note  string
	}{
		"zero":                     {0, "x"},
		"deduction without a note": {-50, "   "},
		"deduction past zero":      {-101, "x"},
		"absurdly large bonus":     {maxAdjustmentCents + 1, ""},
	} {
		if _, err := f.adjust(f.parent, c.cents, c.note); codeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: want InvalidArgument, got %v", name, err)
		}
	}
	if got := f.balance(t); got != 100 {
		t.Errorf("a refused adjustment moved the balance to %d", got)
	}
	f.mustAdjust(t, -100, "exactly to zero is fine")
}

func TestDeleteAdjustment(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	bonus := f.mustAdjust(t, 300, "")
	deduction := f.mustAdjust(t, -100, "x")
	if err := f.undoAdjustment(f.parent, deduction.Id); err != nil {
		t.Fatalf("undo deduction: %v", err)
	}
	if got := f.balance(t); got != 300 {
		t.Errorf("balance = %d, want 300", got)
	}

	payout, err := f.s.CreatePayout(f.parent, connect.NewRequest(&v1.CreatePayoutRequest{ChildId: f.childID, FullPayout: true}))
	if err != nil {
		t.Fatalf("CreatePayout: %v", err)
	}
	if err := f.undoAdjustment(f.parent, bonus.Id); codeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("undoing a paid-out bonus: want FailedPrecondition, got %v", err)
	}
	if got := f.balance(t); got != 0 {
		t.Errorf("the refused undo wasn't rolled back: balance %d", got)
	}
	if _, err := f.s.DeletePayout(f.parent, connect.NewRequest(&v1.DeletePayoutRequest{PayoutId: payout.Msg.Payout.Id})); err != nil {
		t.Fatalf("DeletePayout: %v", err)
	}
	if err := f.undoAdjustment(f.parent, bonus.Id); err != nil {
		t.Errorf("undo after the payout is undone: %v", err)
	}
	if err := f.undoAdjustment(f.parent, bonus.Id); codeOf(err) != connect.CodeNotFound {
		t.Errorf("undoing twice: want NotFound, got %v", err)
	}
}

func TestAdjustments_WhoMayDoWhat(t *testing.T) {
	f := newCompletionFixture(t, cronSchedule("0 0 * * *"))
	mine := f.mustAdjust(t, 300, "mine")
	sibling, err := f.s.CreateUser(f.parent, connect.NewRequest(&v1.CreateUserRequest{FamilyId: f.family, Name: "Sib", Role: v1.UserRole_USER_ROLE_CHILD}))
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := f.s.CreateAdjustment(f.parent, connect.NewRequest(&v1.CreateAdjustmentRequest{ChildId: sibling.Msg.User.Id, Amount: money(5), Note: "private"})); err != nil {
		t.Fatalf("CreateAdjustment: %v", err)
	}
	if _, err := f.s.db.Exec(`UPDATE users SET auth_subject = 'auth0|adjust-child' WHERE id = ?`, f.childID); err != nil {
		t.Fatal(err)
	}
	child := withIdentity("auth0|adjust-child")
	outsider := withIdentity("auth0|adjust-outsider")
	if _, err := f.s.CreateFamily(outsider, connect.NewRequest(&v1.CreateFamilyRequest{Name: "Others"})); err != nil {
		t.Fatalf("CreateFamily: %v", err)
	}

	list := func(ctx context.Context) ([]*v1.Adjustment, error) {
		resp, err := f.s.ListAdjustments(ctx, connect.NewRequest(&v1.ListAdjustmentsRequest{FamilyId: f.family, ChildId: sibling.Msg.User.Id}))
		if err != nil {
			return nil, err
		}
		return resp.Msg.Adjustments, nil
	}
	for name, ctx := range map[string]context.Context{"child": child, "outsider": outsider, "kiosk": f.kiosk} {
		if _, err := f.adjust(ctx, 100, "x"); err == nil {
			t.Errorf("%s could give a bonus", name)
		}
		if err := f.undoAdjustment(ctx, mine.Id); err == nil {
			t.Errorf("%s could undo a bonus", name)
		}
		// Asking for the sibling's: a child gets their own instead.
		got, err := list(ctx)
		if name == "child" {
			if err != nil || len(got) != 1 || got[0].Note != "mine" {
				t.Errorf("child sees %v, %v; want only their own", got, err)
			}
		} else if err == nil {
			t.Errorf("%s could list adjustments: %v", name, got)
		}
	}
}

func TestBonusMessage_InTheDevicesLanguage(t *testing.T) {
	for _, c := range []struct{ lang, note, body string }{
		{"", "", "You got a bonus of 50.00"},
		{"nb", "Gratulerer med dagen", "Du fikk en bonus på 50,00: Gratulerer med dagen"},
		{"nn", "", "Du fekk ein bonus på 50,00"},
		{"sv", "", "Du fick en bonus på 50,00"},
	} {
		if got := bonusMessage(c.lang, c.note, 5000)["body"]; got != c.body {
			t.Errorf("%q: got %q", c.lang, got)
		}
	}
}
