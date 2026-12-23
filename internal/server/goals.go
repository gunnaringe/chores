package server

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/gunnaringe/chores/gen/chores/v1"
)

// authorizeGoalChange lets a child's goal be changed by that child or a
// parent. The kiosk has no identity, so requireSelfOrParent refuses it.
func (s *Server) authorizeGoalChange(ctx context.Context, childID string) error {
	if childID == "" {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("child_id is required"))
	}
	child, err := s.getUser(ctx, childID)
	if err != nil {
		return err
	}
	if err := s.requireMembership(ctx, child.FamilyId); err != nil {
		return err
	}
	if err := s.requireSelfOrParent(ctx, child.FamilyId, childID); err != nil {
		return err
	}
	if child.Role != v1.UserRole_USER_ROLE_CHILD {
		return connect.NewError(connect.CodeInvalidArgument, errors.New("only a child can have a savings goal"))
	}
	return nil
}

func (s *Server) SetSavingsGoal(ctx context.Context, req *connect.Request[v1.SetSavingsGoalRequest]) (*connect.Response[v1.SetSavingsGoalResponse], error) {
	childID := req.Msg.GetChildId()
	if err := s.authorizeGoalChange(ctx, childID); err != nil {
		return nil, err
	}
	title := strings.TrimSpace(req.Msg.GetTitle())
	amount := req.Msg.GetAmount().GetCents()
	switch {
	case title == "":
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("title is required"))
	case amount <= 0:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("amount must be greater than zero"))
	case amount > maxAdjustmentCents:
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("amount is too large"))
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO savings_goals (child_id, title, amount_cents, created_at) VALUES (?, ?, ?, ?)
		 ON CONFLICT (child_id) DO UPDATE SET title = excluded.title, amount_cents = excluded.amount_cents, created_at = excluded.created_at`,
		childID, title, amount, formatTime(nowUTC()),
	); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("set savings goal: %w", err))
	}
	return connect.NewResponse(&v1.SetSavingsGoalResponse{
		Goal: &v1.SavingsGoal{Title: title, Amount: money(amount)},
	}), nil
}

func (s *Server) DeleteSavingsGoal(ctx context.Context, req *connect.Request[v1.DeleteSavingsGoalRequest]) (*connect.Response[v1.DeleteSavingsGoalResponse], error) {
	childID := req.Msg.GetChildId()
	if err := s.authorizeGoalChange(ctx, childID); err != nil {
		return nil, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM savings_goals WHERE child_id = ?`, childID); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("delete savings goal: %w", err))
	}
	return connect.NewResponse(&v1.DeleteSavingsGoalResponse{}), nil
}
