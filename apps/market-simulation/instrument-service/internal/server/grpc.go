// Package server implements the InstrumentService gRPC and HTTP endpoints.
package server

import (
	"context"

	"tickr/apps/market-simulation/instrument-service/internal/domain"
	"tickr/apps/market-simulation/instrument-service/internal/store"
	apperrors "tickr/pkg/errors"
	commonv1 "tickr/shared/gen/go/common/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// InstrumentGRPCServer implements marketv1.InstrumentServiceServer.
type InstrumentGRPCServer struct {
	marketv1.UnimplementedInstrumentServiceServer
	repo store.Repository
}

// NewInstrumentGRPCServer constructs an InstrumentGRPCServer backed by repo.
func NewInstrumentGRPCServer(repo store.Repository) *InstrumentGRPCServer {
	return &InstrumentGRPCServer{repo: repo}
}

func (s *InstrumentGRPCServer) ListExchanges(ctx context.Context, _ *marketv1.ListExchangesRequest) (*marketv1.ListExchangesResponse, error) {
	exchanges, err := s.repo.ListExchanges(ctx)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	resp := &marketv1.ListExchangesResponse{
		Exchanges: make([]*marketv1.Exchange, 0, len(exchanges)),
	}
	for _, ex := range exchanges {
		resp.Exchanges = append(resp.Exchanges, &marketv1.Exchange{
			ExchangeId:   ex.ExchangeID,
			Name:         ex.Name,
			Currency:     ex.Currency,
			Timezone:     ex.Timezone,
			SessionOpen:  ex.SessionOpen,
			SessionClose: ex.SessionClose,
			Status:       ex.Status,
		})
	}
	return resp, nil
}

func (s *InstrumentGRPCServer) ListInstruments(ctx context.Context, req *marketv1.ListInstrumentsRequest) (*marketv1.ListInstrumentsResponse, error) {
	items, err := s.repo.ListInstruments(ctx, req.GetExchangeId(), req.GetTradingStatus())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	resp := &marketv1.ListInstrumentsResponse{
		Instruments: make([]*marketv1.Instrument, 0, len(items)),
	}
	for _, inst := range items {
		resp.Instruments = append(resp.Instruments, toProtoInstrument(inst))
	}
	return resp, nil
}

func (s *InstrumentGRPCServer) GetInstrument(ctx context.Context, req *marketv1.GetInstrumentRequest) (*marketv1.GetInstrumentResponse, error) {
	inst, err := s.repo.GetInstrument(ctx, req.GetExchangeId(), req.GetSymbol())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &marketv1.GetInstrumentResponse{Instrument: toProtoInstrument(inst)}, nil
}

func (s *InstrumentGRPCServer) UpdateInstrumentConfig(ctx context.Context, req *marketv1.UpdateInstrumentConfigRequest) (*marketv1.UpdateInstrumentConfigResponse, error) {
	if req.GetTradingStatus() != "" {
		switch req.GetTradingStatus() {
		case "ACTIVE", "HALTED", "SUSPENDED":
		default:
			return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, "invalid trading_status"))
		}
	}
	inst, err := s.repo.UpdateInstrumentConfig(ctx, domain.UpdateInstrumentParams{
		InstrumentID:        req.GetInstrumentId(),
		TradingStatus:       req.GetTradingStatus(),
		VolatilityAnnualBPS: req.GetVolatilityAnnualBps(),
		DriftAnnualBPS:      req.GetDriftAnnualBps(),
		TickSizeMinor:       req.GetTickSizeMinor(),
		LotSize:             req.GetLotSize(),
	})
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &marketv1.UpdateInstrumentConfigResponse{Instrument: toProtoInstrument(inst)}, nil
}

func (s *InstrumentGRPCServer) GetSessions(ctx context.Context, req *marketv1.GetSessionsRequest) (*marketv1.GetSessionsResponse, error) {
	sessions, err := s.repo.GetSessions(ctx, req.GetExchangeId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	resp := &marketv1.GetSessionsResponse{
		Sessions: make([]*marketv1.MarketSession, 0, len(sessions)),
	}
	for _, sess := range sessions {
		resp.Sessions = append(resp.Sessions, &marketv1.MarketSession{
			ExchangeId:   sess.ExchangeID,
			Timezone:     sess.Timezone,
			SessionOpen:  sess.SessionOpen,
			SessionClose: sess.SessionClose,
			State:        sess.State,
			LogicalTime:  timestamppb.New(sess.LogicalTime),
		})
	}
	return resp, nil
}

func toProtoInstrument(inst domain.Instrument) *marketv1.Instrument {
	return &marketv1.Instrument{
		Id:         inst.ID,
		ExchangeId: inst.ExchangeID,
		Symbol:     inst.Symbol,
		Name:       inst.Name,
		Sector:     inst.Sector,
		Currency:   inst.Currency,
		TickSizeMinor: inst.TickSizeMinor,
		LotSize:    inst.LotSize,
		BasePrice: &commonv1.Money{
			Currency:   inst.Currency,
			MinorUnits: inst.BasePriceMinor,
			Scale:      2,
		},
		VolatilityAnnualBps: inst.VolatilityAnnualBPS,
		DriftAnnualBps:      inst.DriftAnnualBPS,
		TradingStatus:       inst.TradingStatus,
	}
}
