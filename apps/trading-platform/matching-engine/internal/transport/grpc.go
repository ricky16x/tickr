// Package transport exposes MatchingService gRPC RPCs and Kafka market-tick/book ingestion.
package transport

import (
	"context"
	"fmt"
	"strings"
	"time"

	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	commonv1 "tickr/shared/gen/go/common/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GRPCServer implements matchingv1.MatchingServiceServer backed by the per-instrument ActorManager.
type GRPCServer struct {
	matchingv1.UnimplementedMatchingServiceServer
	mgr *actors.Manager
}

// NewGRPCServer constructs a MatchingService gRPC server.
func NewGRPCServer(mgr *actors.Manager) *GRPCServer {
	return &GRPCServer{mgr: mgr}
}

func CanonicalInstrumentID(exchangeID, symbol string) string {
	ex := strings.ToUpper(strings.TrimSpace(exchangeID))
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	if ex == "" || sym == "" {
		return ""
	}
	return ex + ":" + sym
}

func currencyForExchange(exchangeID, cur string) string {
	if strings.TrimSpace(cur) != "" {
		return strings.ToUpper(strings.TrimSpace(cur))
	}
	if strings.EqualFold(exchangeID, "US-SIM") {
		return "USD"
	}
	return "INR"
}

func (s *GRPCServer) EnqueueCommand(ctx context.Context, req *matchingv1.EnqueueCommandRequest) (*matchingv1.EnqueueCommandResponse, error) {
	instID := CanonicalInstrumentID(req.GetExchangeId(), req.GetSymbol())
	if instID == "" {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "exchange_id and symbol are required"))
	}
	if callerUID := pkgauth.VerifiedUserFromIncomingContext(ctx); callerUID != "" && strings.TrimSpace(req.GetUserId()) != callerUID {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeForbidden, "verified caller user_id mismatch"))
	}

	cmdType := ""
	switch req.GetCommandType() {
	case matchingv1.CommandType_COMMAND_TYPE_SUBMIT:
		cmdType = matching.CmdSubmit
	case matchingv1.CommandType_COMMAND_TYPE_CANCEL:
		cmdType = matching.CmdCancel
	case matchingv1.CommandType_COMMAND_TYPE_MODIFY:
		cmdType = matching.CmdModify
	case matchingv1.CommandType_COMMAND_TYPE_EXPIRE:
		cmdType = matching.CmdExpire
	default:
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "unsupported command_type"))
	}

	cur := currencyForExchange(req.GetExchangeId(), req.GetPrice().GetCurrency())
	var exp *time.Time
	if req.GetExpiresAt() != nil && req.GetExpiresAt().IsValid() {
		t := req.GetExpiresAt().AsTime().UTC()
		exp = &t
	}

	cmd := matching.Command{
		CommandID:      req.GetCommandId(),
		Type:           cmdType,
		InstrumentID:   instID,
		ExchangeID:     strings.ToUpper(strings.TrimSpace(req.GetExchangeId())),
		Symbol:         strings.ToUpper(strings.TrimSpace(req.GetSymbol())),
		Currency:       cur,
		OrderID:        req.GetOrderId(),
		UserID:         req.GetUserId(),
		AccountID:      req.GetAccountId(),
		Side:           strings.ToUpper(strings.TrimSpace(req.GetSide())),
		OrderType:      strings.ToUpper(strings.TrimSpace(req.GetOrderType())),
		TimeInForce:    strings.ToUpper(strings.TrimSpace(req.GetTimeInForce())),
		Quantity:       req.GetQuantity(),
		PriceMinor:     req.GetPrice().GetMinorUnits(),
		StopPriceMinor: req.GetStopPrice().GetMinorUnits(),
		MaxPriceMinor:  req.GetMaxPrice().GetMinorUnits(),
		ReservationID:  req.GetReservationId(),
		CorrelationID:  req.GetCorrelationId(),
		ExpiresAt:      exp,
		Now:            time.Now().UTC(),
	}

	res, err := s.mgr.Dispatch(ctx, cmd)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}

	return &matchingv1.EnqueueCommandResponse{
		CommandId:               res.CommandID,
		Accepted:                res.Accepted,
		EnqueuedAt:              timestamppb.New(res.ProcessedAt),
		OrderStatus:             res.OrderStatus,
		FilledQuantity:          res.FilledQuantity,
		RemainingQuantity:       res.RemainingQuantity,
		AvgFillPrice:            &commonv1.Money{Currency: cur, MinorUnits: res.AvgFillPriceMinor, Scale: 2},
		Trades:                  toProtoTrades(res.Trades),
		RejectionReason:         res.RejectionReason,
		Duplicate:               res.Duplicate,
		CumulativeNotionalMinor: res.CumulativeNotionalMinor,
	}, nil
}

func (s *GRPCServer) GetCommandResult(ctx context.Context, req *matchingv1.GetCommandResultRequest) (*matchingv1.EnqueueCommandResponse, error) {
	cmdID := strings.TrimSpace(req.GetCommandId())
	if cmdID == "" {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "command_id is required"))
	}
	res, found, err := s.mgr.LookupCommandResult(ctx, cmdID)
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.Wrap(apperrors.CodeUnavailable, "lookup matching command", err))
	}
	if !found {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeNotFound, "command not found"))
	}
	cur := "INR"
	if len(res.Trades) > 0 && res.Trades[0].Currency != "" {
		cur = res.Trades[0].Currency
	}
	return &matchingv1.EnqueueCommandResponse{
		CommandId:               res.CommandID,
		Accepted:                res.Accepted,
		EnqueuedAt:              timestamppb.New(res.ProcessedAt),
		OrderStatus:             res.OrderStatus,
		FilledQuantity:          res.FilledQuantity,
		RemainingQuantity:       res.RemainingQuantity,
		AvgFillPrice:            &commonv1.Money{Currency: cur, MinorUnits: res.AvgFillPriceMinor, Scale: 2},
		Trades:                  toProtoTrades(res.Trades),
		RejectionReason:         res.RejectionReason,
		Duplicate:               true,
		CumulativeNotionalMinor: res.CumulativeNotionalMinor,
	}, nil
}

func (s *GRPCServer) UpdateSyntheticBook(ctx context.Context, req *matchingv1.UpdateSyntheticBookRequest) (*matchingv1.UpdateSyntheticBookResponse, error) {
	instID := strings.TrimSpace(req.GetInstrumentId())
	if instID == "" {
		instID = CanonicalInstrumentID(req.GetExchangeId(), req.GetSymbol())
	}
	if instID == "" {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "instrument_id or exchange_id+symbol required"))
	}

	bids := make([]orderbook.SyntheticLevel, 0, len(req.GetBids()))
	for _, b := range req.GetBids() {
		bids = append(bids, orderbook.SyntheticLevel{PriceMinor: b.GetPrice().GetMinorUnits(), Quantity: b.GetQuantity()})
	}
	asks := make([]orderbook.SyntheticLevel, 0, len(req.GetAsks()))
	for _, a := range req.GetAsks() {
		asks = append(asks, orderbook.SyntheticLevel{PriceMinor: a.GetPrice().GetMinorUnits(), Quantity: a.GetQuantity()})
	}

	cmd := matching.Command{
		CommandID:    fmt.Sprintf("syn-rpc-%s-%d-%d", instID, req.GetSequence(), time.Now().UnixNano()),
		Type:         matching.CmdSyntheticBook,
		InstrumentID: instID,
		ExchangeID:   req.GetExchangeId(),
		Symbol:       req.GetSymbol(),
		Currency:     currencyForExchange(req.GetExchangeId(), req.GetCurrency()),
		SynBids:      bids,
		SynAsks:      asks,
		Now:          time.Now().UTC(),
	}
	if _, err := s.mgr.Dispatch(ctx, cmd); err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &matchingv1.UpdateSyntheticBookResponse{Updated: true}, nil
}

func (s *GRPCServer) EvaluatePriceTick(ctx context.Context, req *matchingv1.EvaluatePriceTickRequest) (*matchingv1.EvaluatePriceTickResponse, error) {
	if strings.TrimSpace(req.GetInstrumentId()) == "" {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "instrument_id is required"))
	}
	now := time.Now().UTC()
	if req.GetSimulationTime() != nil && req.GetSimulationTime().IsValid() {
		now = req.GetSimulationTime().AsTime().UTC()
	}
	res, err := s.mgr.Dispatch(ctx, matching.Command{
		CommandID:      fmt.Sprintf("tick-rpc-%s-%d-%d", req.GetInstrumentId(), req.GetSequence(), time.Now().UnixNano()),
		Type:           matching.CmdPriceTick,
		InstrumentID:   req.GetInstrumentId(),
		LastPriceMinor: req.GetLastPrice().GetMinorUnits(),
		Now:            now,
	})
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	triggered := int32(0)
	for _, ev := range res.Events {
		if ev.EventType == matching.EventOrderTriggered {
			triggered++
		}
	}
	return &matchingv1.EvaluatePriceTickResponse{
		TriggeredOrders: triggered,
		Trades:          toProtoTrades(res.Trades),
	}, nil
}

func (s *GRPCServer) GetBookSnapshot(ctx context.Context, req *matchingv1.GetBookSnapshotRequest) (*matchingv1.GetBookSnapshotResponse, error) {
	instID := CanonicalInstrumentID(req.GetExchangeId(), req.GetSymbol())
	if instID == "" {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "exchange_id and symbol are required"))
	}
	cur := currencyForExchange(req.GetExchangeId(), "")
	depth, seq, ok := s.mgr.Depth(ctx, instID, int(req.GetDepth()))
	if !ok {
		return &matchingv1.GetBookSnapshotResponse{InstrumentId: instID}, nil
	}

	out := &matchingv1.GetBookSnapshotResponse{
		InstrumentId: instID,
		LastSequence: seq,
		Bids:         make([]*matchingv1.BookDepthLevel, 0, len(depth.Bids)),
		Asks:         make([]*matchingv1.BookDepthLevel, 0, len(depth.Asks)),
	}
	for _, l := range depth.Bids {
		out.Bids = append(out.Bids, &matchingv1.BookDepthLevel{
			Price:             &commonv1.Money{Currency: cur, MinorUnits: l.PriceMinor, Scale: 2},
			UserQuantity:      l.UserQuantity,
			SyntheticQuantity: l.SyntheticQuantity,
			TotalQuantity:     l.TotalQuantity,
			OrderCount:        int32(l.OrderCount),
		})
	}
	for _, l := range depth.Asks {
		out.Asks = append(out.Asks, &matchingv1.BookDepthLevel{
			Price:             &commonv1.Money{Currency: cur, MinorUnits: l.PriceMinor, Scale: 2},
			UserQuantity:      l.UserQuantity,
			SyntheticQuantity: l.SyntheticQuantity,
			TotalQuantity:     l.TotalQuantity,
			OrderCount:        int32(l.OrderCount),
		})
	}
	return out, nil
}

func toProtoTrades(trades []matching.TradeRecord) []*matchingv1.TradeSummary {
	out := make([]*matchingv1.TradeSummary, 0, len(trades))
	for _, tr := range trades {
		out = append(out, &matchingv1.TradeSummary{
			TradeId:          tr.TradeID,
			InstrumentId:     tr.InstrumentID,
			MatchSequence:    tr.MatchSequence,
			Price:            &commonv1.Money{Currency: tr.Currency, MinorUnits: tr.PriceMinor, Scale: 2},
			Quantity:         tr.Quantity,
			BuyOrderId:       tr.BuyOrderID,
			SellOrderId:      tr.SellOrderID,
			BuyerUserId:      tr.BuyerUserID,
			SellerUserId:     tr.SellerUserID,
			CounterpartyType: tr.CounterpartyType,
			LiquidityRole:    tr.LiquidityRole,
			ExecutedAt:       timestamppb.New(tr.ExecutedAt),
		})
	}
	return out
}
