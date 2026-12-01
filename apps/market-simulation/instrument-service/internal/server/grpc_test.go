package server

import (
	"context"
	"testing"
	"time"

	"tickr/apps/market-simulation/instrument-service/internal/domain"
	apperrors "tickr/pkg/errors"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type stubRepo struct {
	instruments map[string]domain.Instrument
}

func (s *stubRepo) ListExchanges(context.Context) ([]domain.Exchange, error) {
	return []domain.Exchange{{ExchangeID: "NSE-SIM", Currency: "INR", Timezone: "Asia/Kolkata", SessionOpen: "09:15:00", SessionClose: "15:30:00", Status: "ACTIVE"}}, nil
}

func (s *stubRepo) ListInstruments(_ context.Context, exchangeID, _ string) ([]domain.Instrument, error) {
	var out []domain.Instrument
	for _, inst := range s.instruments {
		if exchangeID == "" || inst.ExchangeID == exchangeID {
			out = append(out, inst)
		}
	}
	return out, nil
}

func (s *stubRepo) GetInstrument(_ context.Context, _, symbol string) (domain.Instrument, error) {
	for _, inst := range s.instruments {
		if inst.Symbol == symbol || inst.ID == symbol {
			return inst, nil
		}
	}
	return domain.Instrument{}, apperrors.New(apperrors.CodeNotFound, "not found")
}

func (s *stubRepo) UpdateInstrumentConfig(_ context.Context, params domain.UpdateInstrumentParams) (domain.Instrument, error) {
	inst, ok := s.instruments[params.InstrumentID]
	if !ok {
		return domain.Instrument{}, apperrors.New(apperrors.CodeNotFound, "not found")
	}
	if params.TradingStatus != "" {
		inst.TradingStatus = params.TradingStatus
	}
	if params.VolatilityAnnualBPS > 0 {
		inst.VolatilityAnnualBPS = params.VolatilityAnnualBPS
	}
	s.instruments[params.InstrumentID] = inst
	return inst, nil
}

func (s *stubRepo) GetSessions(context.Context, string) ([]domain.MarketSession, error) {
	return []domain.MarketSession{{ExchangeID: "NSE-SIM", State: "OPEN", LogicalTime: time.Now().UTC()}}, nil
}

func TestInstrumentGRPCServer(t *testing.T) {
	repo := &stubRepo{
		instruments: map[string]domain.Instrument{
			"NSE-SIM:RELIANCE": {
				ID: "NSE-SIM:RELIANCE", ExchangeID: "NSE-SIM", Symbol: "RELIANCE",
				Currency: "INR", TickSizeMinor: 5, LotSize: 1, BasePriceMinor: 294500,
				VolatilityAnnualBPS: 2200, DriftAnnualBPS: 850, TradingStatus: "ACTIVE",
			},
		},
	}
	srv := NewInstrumentGRPCServer(repo)

	resp, err := srv.GetInstrument(context.Background(), &marketv1.GetInstrumentRequest{Symbol: "RELIANCE"})
	if err != nil {
		t.Fatalf("GetInstrument failed: %v", err)
	}
	if resp.GetInstrument().GetBasePrice().GetMinorUnits() != 294500 {
		t.Fatalf("unexpected base price: %+v", resp.GetInstrument())
	}

	upd, err := srv.UpdateInstrumentConfig(context.Background(), &marketv1.UpdateInstrumentConfigRequest{
		InstrumentId:        "NSE-SIM:RELIANCE",
		TradingStatus:       "HALTED",
		VolatilityAnnualBps: 3500,
	})
	if err != nil {
		t.Fatalf("UpdateInstrumentConfig failed: %v", err)
	}
	if upd.GetInstrument().GetTradingStatus() != "HALTED" || upd.GetInstrument().GetVolatilityAnnualBps() != 3500 {
		t.Fatalf("unexpected updated instrument: %+v", upd.GetInstrument())
	}

	_, err = srv.UpdateInstrumentConfig(context.Background(), &marketv1.UpdateInstrumentConfigRequest{
		InstrumentId:  "NSE-SIM:RELIANCE",
		TradingStatus: "BROKEN",
	})
	if st, ok := status.FromError(err); !ok || st.Code() != codes.InvalidArgument {
		t.Fatalf("expected InvalidArgument, got %v", err)
	}
}
