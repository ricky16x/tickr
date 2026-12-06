package server

import (
	"context"
	"time"

	"tickr/apps/trading-platform/portfolio-service/internal/service"
	apperrors "tickr/pkg/errors"
	commonv1 "tickr/shared/gen/go/common/v1"
	portfoliov1 "tickr/shared/gen/go/portfolio/v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GRPCServer implements portfoliov1.PortfolioServiceServer.
type GRPCServer struct {
	portfoliov1.UnimplementedPortfolioServiceServer
	coord *service.Coordinator
}

// NewGRPCServer constructs a PortfolioService gRPC server.
func NewGRPCServer(coord *service.Coordinator) *GRPCServer {
	return &GRPCServer{coord: coord}
}

func (s *GRPCServer) GetSummary(ctx context.Context, req *portfoliov1.GetSummaryRequest) (*portfoliov1.GetSummaryResponse, error) {
	summaries, vals, err := s.coord.GetSummary(ctx, req.GetUserId(), req.GetCurrency())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	openCount := int32(0)
	for _, v := range vals {
		if v.TotalQuantity > 0 {
			openCount++
		}
	}
	accounts := make([]*portfoliov1.CurrencySummary, 0, len(summaries))
	for _, a := range summaries {
		cur := string(a.Currency)
		accounts = append(accounts, &portfoliov1.CurrencySummary{
			AccountId:           a.AccountID,
			Currency:            cur,
			CashAvailable:       &commonv1.Money{Currency: cur, MinorUnits: a.CashAvailableMinor, Scale: 2},
			CashReserved:        &commonv1.Money{Currency: cur, MinorUnits: a.CashReservedMinor, Scale: 2},
			CashTotal:           &commonv1.Money{Currency: cur, MinorUnits: a.CashTotalMinor, Scale: 2},
			HoldingsMarketValue: &commonv1.Money{Currency: cur, MinorUnits: a.HoldingsMarketMinor, Scale: 2},
			TotalCostBasis:      &commonv1.Money{Currency: cur, MinorUnits: a.TotalCostBasisMinor, Scale: 2},
			RealizedPnl:         &commonv1.Money{Currency: cur, MinorUnits: a.RealizedPnLMinor, Scale: 2},
			UnrealizedPnl:       &commonv1.Money{Currency: cur, MinorUnits: a.UnrealizedPnLMinor, Scale: 2},
			TotalEquity:         &commonv1.Money{Currency: cur, MinorUnits: a.TotalEquityMinor, Scale: 2},
		})
	}
	return &portfoliov1.GetSummaryResponse{
		UserId:             req.GetUserId(),
		Accounts:           accounts,
		OpenPositionsCount: openCount,
		EvaluatedAt:        timestamppb.New(time.Now().UTC()),
	}, nil
}

func (s *GRPCServer) ListPositions(ctx context.Context, req *portfoliov1.ListPositionsRequest) (*portfoliov1.ListPositionsResponse, error) {
	vals, err := s.coord.ListPositions(ctx, req.GetUserId(), req.GetCurrency(), req.GetIncludeZero())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := make([]*portfoliov1.PositionEntry, 0, len(vals))
	for _, v := range vals {
		out = append(out, &portfoliov1.PositionEntry{
			AccountId:         v.AccountID,
			UserId:            v.UserID,
			InstrumentId:      v.InstrumentID,
			ExchangeId:        v.ExchangeID,
			Symbol:            v.Symbol,
			Currency:          v.Currency,
			TotalQuantity:     v.TotalQuantity,
			ReservedQuantity:  v.ReservedQuantity,
			AvailableQuantity: v.AvailableQuantity,
			AvgCost:           &commonv1.Money{Currency: v.Currency, MinorUnits: v.AvgCostMinor, Scale: 2},
			TotalCost:         &commonv1.Money{Currency: v.Currency, MinorUnits: v.TotalCostMinor, Scale: 2},
			MarketPrice:       &commonv1.Money{Currency: v.Currency, MinorUnits: v.MarketPriceMinor, Scale: 2},
			MarketValue:       &commonv1.Money{Currency: v.Currency, MinorUnits: v.MarketValueMinor, Scale: 2},
			RealizedPnl:       &commonv1.Money{Currency: v.Currency, MinorUnits: v.RealizedPnLMinor, Scale: 2},
			UnrealizedPnl:     &commonv1.Money{Currency: v.Currency, MinorUnits: v.UnrealizedPnLMinor, Scale: 2},
			UpdatedAt:         timestamppb.New(v.UpdatedAt),
		})
	}
	return &portfoliov1.ListPositionsResponse{Positions: out}, nil
}

func (s *GRPCServer) ListTrades(ctx context.Context, req *portfoliov1.ListTradesRequest) (*portfoliov1.ListTradesResponse, error) {
	trades, total, err := s.coord.ListTrades(ctx, req.GetUserId(), req.GetInstrumentId(), int(req.GetLimit()), int(req.GetOffset()))
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := make([]*portfoliov1.TradeExecutionRecord, 0, len(trades))
	for _, t := range trades {
		var settledAt *timestamppb.Timestamp
		if t.SettledAt != nil {
			settledAt = timestamppb.New(*t.SettledAt)
		}
		out = append(out, &portfoliov1.TradeExecutionRecord{
			TradeId:             t.TradeID,
			OrderId:             t.OrderID,
			UserId:              t.UserID,
			AccountId:           t.AccountID,
			InstrumentId:        t.InstrumentID,
			ExchangeId:          t.ExchangeID,
			Symbol:              t.Symbol,
			Side:                t.Side,
			Quantity:            t.Quantity,
			Price:               &commonv1.Money{Currency: t.Currency, MinorUnits: t.PriceMinor, Scale: 2},
			Notional:            &commonv1.Money{Currency: t.Currency, MinorUnits: t.NotionalMinor, Scale: 2},
			RealizedPnl:         &commonv1.Money{Currency: t.Currency, MinorUnits: t.RealizedPnLMinor, Scale: 2},
			CounterpartyType:    t.CounterpartyType,
			LiquidityRole:       t.LiquidityRole,
			SettlementStatus:    t.SettlementStatus,
			LedgerTransactionId: t.LedgerTransactionID,
			ExecutedAt:          timestamppb.New(t.ExecutedAt),
			SettledAt:           settledAt,
		})
	}
	return &portfoliov1.ListTradesResponse{Trades: out, Total: int32(total)}, nil
}

func (s *GRPCServer) GetPerformance(ctx context.Context, req *portfoliov1.GetPerformanceRequest) (*portfoliov1.GetPerformanceResponse, error) {
	snaps, err := s.coord.GetPerformance(ctx, req.GetUserId(), req.GetCurrency(), int(req.GetLimit()))
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := make([]*portfoliov1.PortfolioSnapshotPoint, 0, len(snaps))
	for _, sn := range snaps {
		cur := string(sn.Currency)
		out = append(out, &portfoliov1.PortfolioSnapshotPoint{
			SnapshotId:          sn.ID,
			AccountId:           sn.AccountID,
			Currency:            cur,
			CashTotal:           &commonv1.Money{Currency: cur, MinorUnits: sn.CashTotalMinor, Scale: 2},
			HoldingsMarketValue: &commonv1.Money{Currency: cur, MinorUnits: sn.HoldingsMarketMinor, Scale: 2},
			TotalEquity:         &commonv1.Money{Currency: cur, MinorUnits: sn.TotalEquityMinor, Scale: 2},
			RealizedPnl:         &commonv1.Money{Currency: cur, MinorUnits: sn.RealizedPnLMinor, Scale: 2},
			UnrealizedPnl:       &commonv1.Money{Currency: cur, MinorUnits: sn.UnrealizedPnLMinor, Scale: 2},
			CapturedAt:          timestamppb.New(sn.CapturedAt),
		})
	}
	return &portfoliov1.GetPerformanceResponse{Snapshots: out}, nil
}

func (s *GRPCServer) TriggerSnapshot(ctx context.Context, req *portfoliov1.TriggerSnapshotRequest) (*portfoliov1.TriggerSnapshotResponse, error) {
	created, err := s.coord.CaptureSnapshots(ctx, req.GetUserId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &portfoliov1.TriggerSnapshotResponse{SnapshotsCreated: int32(created)}, nil
}

func (s *GRPCServer) ReconcilePortfolio(ctx context.Context, req *portfoliov1.ReconcilePortfolioRequest) (*portfoliov1.ReconcilePortfolioResponse, error) {
	rep, err := s.coord.ReconcilePortfolio(ctx, req.GetUserId(), req.GetRepair())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &portfoliov1.ReconcilePortfolioResponse{
		RunId:            rep.RunID,
		Status:           rep.Status,
		CheckedTrades:    rep.CheckedTrades,
		CheckedPositions: rep.CheckedPositions,
		CheckedOrders:    rep.CheckedOrders,
		DiscrepancyCount: rep.DiscrepancyCount,
		RepairedCount:    rep.RepairedCount,
		Details:          rep.Details,
	}, nil
}

func (s *GRPCServer) GetAvailableShares(ctx context.Context, req *portfoliov1.GetAvailableSharesRequest) (*portfoliov1.GetAvailableSharesResponse, error) {
	tot, res, err := s.coord.GetAvailableShares(ctx, req.GetAccountId(), req.GetInstrumentId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &portfoliov1.GetAvailableSharesResponse{
		TotalQuantity:    tot,
		ReservedQuantity: res,
	}, nil
}

func (s *GRPCServer) ReserveSecurities(ctx context.Context, req *portfoliov1.ReserveSecuritiesRequest) (*portfoliov1.ReserveSecuritiesResponse, error) {
	resID, err := s.coord.ReserveSecurities(ctx, req.GetIdempotencyKey(), req.GetAccountId(), req.GetUserId(), req.GetInstrumentId(), req.GetOrderId(), req.GetQuantity())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &portfoliov1.ReserveSecuritiesResponse{ReservationId: resID}, nil
}

func (s *GRPCServer) ReleaseSecurities(ctx context.Context, req *portfoliov1.ReleaseSecuritiesRequest) (*portfoliov1.ReleaseSecuritiesResponse, error) {
	var idempKey string
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if vals := md.Get("x-idempotency-key"); len(vals) > 0 {
			idempKey = vals[0]
		}
	}
	if err := s.coord.ReleaseSecuritiesWithIdempotency(ctx, idempKey, req.GetReservationId(), req.GetQuantity(), req.GetExpire()); err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &portfoliov1.ReleaseSecuritiesResponse{Released: true}, nil
}
