package server

import (
	"context"
	"encoding/json"
	"time"

	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/service"
	"tickr/apps/trading-platform/order-service/internal/store"
	apperrors "tickr/pkg/errors"
	commonv1 "tickr/shared/gen/go/common/v1"
	orderv1 "tickr/shared/gen/go/order/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GRPCServer implements orderv1.OrderServiceServer.
type GRPCServer struct {
	orderv1.UnimplementedOrderServiceServer
	coord *service.Coordinator
}

// NewGRPCServer constructs an OrderService gRPC server backed by coord.
func NewGRPCServer(coord *service.Coordinator) *GRPCServer {
	return &GRPCServer{coord: coord}
}

func (g *GRPCServer) SubmitOrder(ctx context.Context, req *orderv1.SubmitOrderRequest) (*orderv1.SubmitOrderResponse, error) {
	var exp *time.Time
	if req.GetExpiresAt() != nil && req.GetExpiresAt().IsValid() {
		t := req.GetExpiresAt().AsTime().UTC()
		exp = &t
	}
	ord, _, rawReplay, err := g.coord.SubmitOrder(ctx, domain.SubmitInput{
		UserID:          req.GetUserId(),
		AccountID:       req.GetAccountId(),
		ExchangeID:      req.GetExchangeId(),
		Symbol:          req.GetSymbol(),
		Side:            protoSideToString(req.GetSide()),
		OrderType:       protoTypeToString(req.GetType()),
		TimeInForce:     protoTIFToString(req.GetTimeInForce()),
		Quantity:        req.GetQuantity(),
		LimitPriceMinor: req.GetLimitPrice().GetMinorUnits(),
		StopPriceMinor:  req.GetStopPrice().GetMinorUnits(),
		IdempotencyKey:  req.GetIdempotencyKey(),
		CorrelationID:   req.GetCorrelationId(),
		ExpiresAt:       exp,
	})
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	if len(rawReplay) > 0 {
		_ = json.Unmarshal(rawReplay, &ord)
	}
	return &orderv1.SubmitOrderResponse{
		OrderId:           ord.ID,
		Status:            ord.Status,
		AcceptedAt:        timestamppb.New(ord.CreatedAt),
		FilledQuantity:    ord.FilledQuantity,
		RemainingQuantity: ord.RemainingQuantity,
		AvgFillPrice:      &commonv1.Money{Currency: ord.Currency, MinorUnits: ord.AvgFillPriceMinor, Scale: 2},
		ReservationId:     ord.ReservationID,
	}, nil
}

func (g *GRPCServer) CancelOrder(ctx context.Context, req *orderv1.CancelOrderRequest) (*orderv1.CancelOrderResponse, error) {
	ord, err := g.coord.CancelOrder(ctx, req.GetUserId(), req.GetOrderId(), req.GetCorrelationId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &orderv1.CancelOrderResponse{
		OrderId:           ord.ID,
		Status:            ord.Status,
		FilledQuantity:    ord.FilledQuantity,
		RemainingQuantity: ord.RemainingQuantity,
	}, nil
}

func (g *GRPCServer) GetOrder(ctx context.Context, req *orderv1.GetOrderRequest) (*orderv1.GetOrderResponse, error) {
	ord, _, err := g.coord.GetOrder(ctx, req.GetUserId(), req.GetOrderId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return toProtoOrder(ord), nil
}

func (g *GRPCServer) ListOrders(ctx context.Context, req *orderv1.ListOrdersRequest) (*orderv1.ListOrdersResponse, error) {
	orders, total, err := g.coord.ListOrders(ctx, store.ListOrdersFilter{
		UserID:     req.GetUserId(),
		AccountID:  req.GetAccountId(),
		ExchangeID: req.GetExchangeId(),
		Symbol:     req.GetSymbol(),
		Status:     req.GetStatus(),
		Limit:      int(req.GetLimit()),
		Offset:     int(req.GetOffset()),
	})
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &orderv1.ListOrdersResponse{
		Orders: make([]*orderv1.GetOrderResponse, 0, len(orders)),
		Total:  int32(total),
	}
	for _, o := range orders {
		out.Orders = append(out.Orders, toProtoOrder(o))
	}
	return out, nil
}

func toProtoOrder(o domain.Order) *orderv1.GetOrderResponse {
	resp := &orderv1.GetOrderResponse{
		OrderId:           o.ID,
		AccountId:         o.AccountID,
		ExchangeId:        o.ExchangeID,
		Symbol:            o.Symbol,
		Side:              stringToProtoSide(o.Side),
		Type:              stringToProtoType(o.OrderType),
		Quantity:          o.Quantity,
		FilledQuantity:    o.FilledQuantity,
		Status:            o.Status,
		UserId:            o.UserID,
		AvgFillPrice:      &commonv1.Money{Currency: o.Currency, MinorUnits: o.AvgFillPriceMinor, Scale: 2},
		RemainingQuantity: o.RemainingQuantity,
		TimeInForce:       stringToProtoTIF(o.TimeInForce),
		ReservationId:     o.ReservationID,
		RejectionReason:   o.RejectionReason,
		CreatedAt:         timestamppb.New(o.CreatedAt),
		UpdatedAt:         timestamppb.New(o.UpdatedAt),
	}
	if o.LimitPriceMinor != nil {
		resp.LimitPrice = &commonv1.Money{Currency: o.Currency, MinorUnits: *o.LimitPriceMinor, Scale: 2}
	}
	if o.StopPriceMinor != nil {
		resp.StopPrice = &commonv1.Money{Currency: o.Currency, MinorUnits: *o.StopPriceMinor, Scale: 2}
	}
	if o.ExpiresAt != nil {
		resp.ExpiresAt = timestamppb.New(*o.ExpiresAt)
	}
	return resp
}

func protoSideToString(s orderv1.OrderSide) string {
	switch s {
	case orderv1.OrderSide_ORDER_SIDE_BUY:
		return domain.SideBuy
	case orderv1.OrderSide_ORDER_SIDE_SELL:
		return domain.SideSell
	default:
		return ""
	}
}

func stringToProtoSide(s string) orderv1.OrderSide {
	switch s {
	case domain.SideBuy:
		return orderv1.OrderSide_ORDER_SIDE_BUY
	case domain.SideSell:
		return orderv1.OrderSide_ORDER_SIDE_SELL
	default:
		return orderv1.OrderSide_ORDER_SIDE_UNSPECIFIED
	}
}

func protoTypeToString(t orderv1.OrderType) string {
	switch t {
	case orderv1.OrderType_ORDER_TYPE_MARKET:
		return domain.OrderTypeMarket
	case orderv1.OrderType_ORDER_TYPE_LIMIT:
		return domain.OrderTypeLimit
	case orderv1.OrderType_ORDER_TYPE_STOP_MARKET:
		return domain.OrderTypeStopMarket
	case orderv1.OrderType_ORDER_TYPE_STOP_LIMIT:
		return domain.OrderTypeStopLimit
	default:
		return ""
	}
}

func stringToProtoType(t string) orderv1.OrderType {
	switch t {
	case domain.OrderTypeMarket:
		return orderv1.OrderType_ORDER_TYPE_MARKET
	case domain.OrderTypeLimit:
		return orderv1.OrderType_ORDER_TYPE_LIMIT
	case domain.OrderTypeStopMarket:
		return orderv1.OrderType_ORDER_TYPE_STOP_MARKET
	case domain.OrderTypeStopLimit:
		return orderv1.OrderType_ORDER_TYPE_STOP_LIMIT
	default:
		return orderv1.OrderType_ORDER_TYPE_UNSPECIFIED
	}
}

func protoTIFToString(t orderv1.TimeInForce) string {
	switch t {
	case orderv1.TimeInForce_TIME_IN_FORCE_DAY:
		return domain.TIFDay
	case orderv1.TimeInForce_TIME_IN_FORCE_GTC:
		return domain.TIFGTC
	case orderv1.TimeInForce_TIME_IN_FORCE_IOC:
		return domain.TIFIOC
	default:
		return ""
	}
}

func stringToProtoTIF(t string) orderv1.TimeInForce {
	switch t {
	case domain.TIFDay:
		return orderv1.TimeInForce_TIME_IN_FORCE_DAY
	case domain.TIFGTC:
		return orderv1.TimeInForce_TIME_IN_FORCE_GTC
	case domain.TIFIOC:
		return orderv1.TimeInForce_TIME_IN_FORCE_IOC
	default:
		return orderv1.TimeInForce_TIME_IN_FORCE_UNSPECIFIED
	}
}
