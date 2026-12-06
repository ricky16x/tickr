// Package server implements the internal LedgerService gRPC endpoints.
package server

import (
	"context"
	"strings"
	"time"

	"tickr/apps/trading-platform/ledger-service/internal/store"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/money"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GRPCServer implements ledgerv1.LedgerServiceServer.
type GRPCServer struct {
	ledgerv1.UnimplementedLedgerServiceServer
	store *store.PostgresLedgerStore
}

// NewGRPCServer constructs a LedgerService gRPC server.
func NewGRPCServer(st *store.PostgresLedgerStore) *GRPCServer {
	return &GRPCServer{store: st}
}

func (s *GRPCServer) CreateAccount(ctx context.Context, req *ledgerv1.CreateAccountRequest) (*ledgerv1.CreateAccountResponse, error) {
	cur := money.Currency(req.GetCurrency())
	var initMinor int64
	if req.GetInitialFunding() != nil {
		if initCur := strings.TrimSpace(req.GetInitialFunding().GetCurrency()); initCur != "" && !strings.EqualFold(initCur, string(cur)) {
			return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "initial_funding currency mismatch"))
		}
		initMinor = req.GetInitialFunding().GetMinorUnits()
	}
	bal, err := s.store.CreateAccount(ctx, req.GetIdempotencyKey(), req.GetUserId(), req.GetTradingAccountId(), cur, initMinor, req.GetCorrelationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.CreateAccountResponse{
		TradingAccountId: bal.TradingAccountID,
		Currency:         string(bal.Currency),
		Available:        &commonv1.Money{Currency: string(bal.Currency), MinorUnits: bal.AvailableMinor, Scale: 2},
		Reserved:         &commonv1.Money{Currency: string(bal.Currency), MinorUnits: bal.ReservedMinor, Scale: 2},
		Status:           bal.Status,
	}, nil
}

func (s *GRPCServer) ReserveFunds(ctx context.Context, req *ledgerv1.ReserveFundsRequest) (*ledgerv1.ReserveFundsResponse, error) {
	amt, err := money.New(req.GetAmount().GetMinorUnits(), money.Currency(req.GetAmount().GetCurrency()))
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, err.Error()))
	}
	var exp *time.Time
	if req.GetExpiresAt() != nil && req.GetExpiresAt().IsValid() {
		t := req.GetExpiresAt().AsTime().UTC()
		exp = &t
	}
	res, err := s.store.ReserveFunds(ctx, req.GetIdempotencyKey(), req.GetAccountId(), req.GetOwnerUserId(), req.GetReferenceId(), amt, exp, req.GetCorrelationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.ReserveFundsResponse{
		ReservationId:   res.ID,
		Status:          res.Status,
		ReservedAt:      timestamppb.New(res.CreatedAt),
		RemainingAmount: &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.RemainingAmountMinor, Scale: 2},
	}, nil
}

func (s *GRPCServer) ReleaseFunds(ctx context.Context, req *ledgerv1.ReleaseFundsRequest) (*ledgerv1.ReleaseFundsResponse, error) {
	var releaseMinor int64
	var cur money.Currency
	if req.GetAmount() != nil {
		amt, err := money.New(req.GetAmount().GetMinorUnits(), money.Currency(req.GetAmount().GetCurrency()))
		if err != nil || amt.MinorUnits <= 0 {
			return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "explicit release amount must be positive with valid currency"))
		}
		releaseMinor = amt.MinorUnits
		cur = amt.Currency
	}
	res, err := s.store.ReleaseFundsWithCurrency(ctx, req.GetIdempotencyKey(), req.GetReservationId(), releaseMinor, cur, false, req.GetCorrelationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.ReleaseFundsResponse{
		ReservationId:   res.ID,
		Status:          res.Status,
		RemainingAmount: &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.RemainingAmountMinor, Scale: 2},
	}, nil
}

func (s *GRPCServer) ExpireReservation(ctx context.Context, req *ledgerv1.ExpireReservationRequest) (*ledgerv1.ExpireReservationResponse, error) {
	res, err := s.store.ReleaseFunds(ctx, req.GetIdempotencyKey(), req.GetReservationId(), 0, true, req.GetCorrelationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.ExpireReservationResponse{
		ReservationId: res.ID,
		Status:        res.Status,
	}, nil
}

func (s *GRPCServer) GetReservation(ctx context.Context, req *ledgerv1.GetReservationRequest) (*ledgerv1.GetReservationResponse, error) {
	res, err := s.store.GetReservation(ctx, req.GetReservationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.GetReservationResponse{
		ReservationId:   res.ID,
		AccountId:       res.TradingAccountID,
		OwnerUserId:     res.OwnerUserID,
		ReferenceId:     res.ReferenceID,
		Status:          res.Status,
		OriginalAmount:  &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.OriginalAmountMinor, Scale: 2},
		RemainingAmount: &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.RemainingAmountMinor, Scale: 2},
		SettledAmount:   &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.SettledAmountMinor, Scale: 2},
	}, nil
}

func (s *GRPCServer) SettleTrade(ctx context.Context, req *ledgerv1.SettleTradeRequest) (*ledgerv1.SettleTradeResponse, error) {
	amt, err := money.New(req.GetSettlementAmount().GetMinorUnits(), money.Currency(req.GetSettlementAmount().GetCurrency()))
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, err.Error()))
	}
	res, err := s.store.SettleTrade(ctx, req.GetIdempotencyKey(), req.GetReservationId(), req.GetReferenceId(), amt, req.GetCorrelationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.SettleTradeResponse{
		SettlementId:        res.SettlementID,
		LedgerTransactionId: res.LedgerTransactionID,
		SettledAt:           timestamppb.New(res.SettledAt),
		RemainingReserved:   &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.RemainingReservedMinor, Scale: 2},
	}, nil
}

func (s *GRPCServer) CreditTradeProceeds(ctx context.Context, req *ledgerv1.CreditTradeProceedsRequest) (*ledgerv1.CreditTradeProceedsResponse, error) {
	amt, err := money.New(req.GetProceeds().GetMinorUnits(), money.Currency(req.GetProceeds().GetCurrency()))
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, err.Error()))
	}
	res, err := s.store.CreditTradeProceeds(
		ctx,
		req.GetIdempotencyKey(),
		req.GetTradingAccountId(),
		req.GetOwnerUserId(),
		req.GetReferenceId(),
		amt,
		req.GetCorrelationId(),
	)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.CreditTradeProceedsResponse{
		SettlementId:        res.SettlementID,
		LedgerTransactionId: res.LedgerTransactionID,
		SettledAt:           timestamppb.New(res.SettledAt),
		AvailableBalance:    &commonv1.Money{Currency: string(res.Currency), MinorUnits: res.AvailableMinor, Scale: 2},
	}, nil
}

func (s *GRPCServer) GetBalance(ctx context.Context, req *ledgerv1.GetBalanceRequest) (*ledgerv1.GetBalanceResponse, error) {
	bal, err := s.store.GetBalance(ctx, req.GetAccountId(), req.GetOwnerUserId(), money.Currency(req.GetCurrency()))
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return toProtoBalance(bal), nil
}

func (s *GRPCServer) ListUserBalances(ctx context.Context, req *ledgerv1.ListUserBalancesRequest) (*ledgerv1.ListUserBalancesResponse, error) {
	items, err := s.store.ListUserBalances(ctx, req.GetOwnerUserId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &ledgerv1.ListUserBalancesResponse{Accounts: make([]*ledgerv1.GetBalanceResponse, 0, len(items))}
	for _, bal := range items {
		out.Accounts = append(out.Accounts, toProtoBalance(bal))
	}
	return out, nil
}

func (s *GRPCServer) Reconcile(ctx context.Context, _ *ledgerv1.ReconcileRequest) (*ledgerv1.ReconcileResponse, error) {
	rep, err := s.store.Reconcile(ctx)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &ledgerv1.ReconcileResponse{
		RunId:               rep.RunID,
		Status:              rep.Status,
		CheckedTransactions: rep.CheckedTransactions,
		CheckedAccounts:     rep.CheckedAccounts,
		DiscrepancyCount:    rep.DiscrepancyCount,
	}, nil
}

func toProtoBalance(bal store.AccountBalance) *ledgerv1.GetBalanceResponse {
	return &ledgerv1.GetBalanceResponse{
		AccountId: bal.TradingAccountID,
		Currency:  string(bal.Currency),
		Available: &commonv1.Money{Currency: string(bal.Currency), MinorUnits: bal.AvailableMinor, Scale: 2},
		Reserved:  &commonv1.Money{Currency: string(bal.Currency), MinorUnits: bal.ReservedMinor, Scale: 2},
		Total:     &commonv1.Money{Currency: string(bal.Currency), MinorUnits: bal.TotalMinor, Scale: 2},
		Status:    bal.Status,
	}
}
