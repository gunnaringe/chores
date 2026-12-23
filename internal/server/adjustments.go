package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

// maxAdjustmentCents, also the limit for a savings goal, is one million in any currency. A payout is bounded by
// the balance and a chore by how often it's due, but nothing else bounds a
// bonus, and SQLite's SUM() fails outright on integer overflow: two absurd
// bonuses would take down every balance in the family.
const maxAdjustmentCents = 1_000_000_00

// CreateAdjustment records a bonus (positive) or a deduction (negative).
// They are rows of their own rather than a made-up chore or a negative
// payout, so "earned" keeps meaning chores and the payout log keeps meaning
// money handed over.
func (s *Server) CreateAdjustment(ctx context.Context, req *connect.Request[v1.CreateAdjustmentRequest]) (*connect.Response[v1.CreateAdjustmentResponse], error) {
	childID := req.Msg.GetChildId()
	if childID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("child_id is required"))
	}
	child, err := s.getUser(ctx, childID)
	if err != nil {
		return nil, err
	}
	if err := s.requireParent(ctx, child.FamilyId); err != nil {
		return nil, err
	}
	if child.Role != v1.UserRole_USER_ROLE_CHILD {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("only a child has a balance to adjust"))
	}
	amount := req.Msg.GetAmount().GetCents()
	note := strings.TrimSpace(req.Msg.GetNote())
	switch {
	case amount == 0:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("amount must not be zero"))
	case amount > maxAdjustmentCents || amount < -maxAdjustmentCents:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("amount is too large"))
	case amount < 0 && note == "":
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("a deduction needs a note saying why"))
	}

	id := newID()
	now := nowUTC()
	// Checked and written in one transaction, for the reason CreatePayout
	// gives: two quick taps must not both deduct from the same balance.
	tooMuch := errors.New("amount exceeds the child's outstanding balance")
	err = s.inTx(ctx, func(q querier) error {
		if amount < 0 {
			balance, err := s.childBalanceCents(ctx, q, childID)
			if err != nil {
				return err
			}
			if balance+amount < 0 {
				return tooMuch
			}
		}
		if _, err := q.ExecContext(ctx,
			`INSERT INTO adjustments (id, child_id, family_id, amount_cents, note, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			id, childID, child.FamilyId, amount, note, formatTime(now),
		); err != nil {
			return fmt.Errorf("create adjustment: %w", err)
		}
		return nil
	})
	if errors.Is(err, tooMuch) {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if amount > 0 {
		s.background.Go(func() { s.notifyBonus(childID, note, amount) })
	}
	return connect.NewResponse(&v1.CreateAdjustmentResponse{
		Adjustment: &v1.Adjustment{
			Id: id, ChildId: childID, FamilyId: child.FamilyId,
			Amount: money(amount), Note: note, CreatedAt: timestampPB(now),
		},
	}), nil
}

// ListAdjustments names both roles instead of asking for plain membership,
// which a kiosk key would satisfy (see requireRole). Anyone in the room can
// read a kiosk, and a reason may be private, so it gets the resulting
// balance and nothing more.
func (s *Server) ListAdjustments(ctx context.Context, req *connect.Request[v1.ListAdjustmentsRequest]) (*connect.Response[v1.ListAdjustmentsResponse], error) {
	familyID := req.Msg.GetFamilyId()
	if familyID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("family_id is required"))
	}
	if err := s.requireRole(ctx, familyID, v1.UserRole_USER_ROLE_PARENT, v1.UserRole_USER_ROLE_CHILD); err != nil {
		return nil, err
	}
	childFilter, err := s.selfFilterForChild(ctx, familyID, req.Msg.GetChildId())
	if err != nil {
		return nil, err
	}
	query := `SELECT id, child_id, family_id, amount_cents, note, created_at FROM adjustments WHERE family_id = ?`
	args := []any{familyID}
	if childFilter != "" {
		query += ` AND child_id = ?`
		args = append(args, childFilter)
	}
	query += ` ORDER BY created_at DESC`

	rows, err := s.ro.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	defer rows.Close()

	var adjustments []*v1.Adjustment
	for rows.Next() {
		var a v1.Adjustment
		var createdAt string
		var amountCents int64
		if err := rows.Scan(&a.Id, &a.ChildId, &a.FamilyId, &amountCents, &a.Note, &createdAt); err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		a.Amount = money(amountCents)
		t, err := parseTime(createdAt)
		if err != nil {
			return nil, connect.NewError(connect.CodeInternal, err)
		}
		a.CreatedAt = timestampPB(t)
		adjustments = append(adjustments, &a)
	}
	if err := rows.Err(); err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&v1.ListAdjustmentsResponse{Adjustments: adjustments}), nil
}

// DeleteAdjustment undoes one recorded by mistake, like DeletePayout. Taking
// back a bonus is a deduction in all but name, so it stops at zero too.
func (s *Server) DeleteAdjustment(ctx context.Context, req *connect.Request[v1.DeleteAdjustmentRequest]) (*connect.Response[v1.DeleteAdjustmentResponse], error) {
	adjustmentID := req.Msg.GetAdjustmentId()
	if adjustmentID == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("adjustment_id is required"))
	}
	notFound := errors.New("adjustment not found")
	var familyID, childID string
	err := s.ro.QueryRowContext(ctx, `SELECT family_id, child_id FROM adjustments WHERE id = ?`, adjustmentID).Scan(&familyID, &childID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, connect.NewError(connect.CodeNotFound, notFound)
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if err := s.requireParent(ctx, familyID); err != nil {
		return nil, err
	}

	spent := errors.New("bonus is already paid out")
	err = s.inTx(ctx, func(q querier) error {
		var amount int64
		err := q.QueryRowContext(ctx, `DELETE FROM adjustments WHERE id = ? RETURNING amount_cents`, adjustmentID).Scan(&amount)
		if errors.Is(err, sql.ErrNoRows) {
			return notFound
		}
		if err != nil {
			return fmt.Errorf("delete adjustment: %w", err)
		}
		if amount < 0 {
			return nil
		}
		balance, err := s.childBalanceCents(ctx, q, childID)
		if err != nil {
			return err
		}
		if balance < 0 {
			return spent // rolls the delete back
		}
		return nil
	})
	switch {
	case errors.Is(err, notFound):
		return nil, connect.NewError(connect.CodeNotFound, err)
	case errors.Is(err, spent):
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	case err != nil:
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(&v1.DeleteAdjustmentResponse{}), nil
}
