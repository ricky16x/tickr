package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tickr/apps/market-simulation/market-data-api/internal/service"
	"tickr/apps/market-simulation/market-data-api/internal/stream"
	apperrors "tickr/pkg/errors"
	commonv1 "tickr/shared/gen/go/common/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type stubMarketRepo struct{}

func (s *stubMarketRepo) ListExchanges(context.Context) ([]service.ExchangeDTO, error) {
	return []service.ExchangeDTO{{ExchangeID: "NSE-SIM", Currency: "INR", Timezone: "Asia/Kolkata", Status: "ACTIVE"}}, nil
}

func (s *stubMarketRepo) ListInstruments(context.Context, string, string) ([]service.InstrumentDTO, error) {
	return []service.InstrumentDTO{{ID: "NSE-SIM:RELIANCE", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR", BasePriceMinor: 294500, BasePrice: "2945.00"}}, nil
}

func (s *stubMarketRepo) GetInstrument(_ context.Context, _, symbol string) (service.InstrumentDTO, error) {
	if symbol == "UNKNOWN" {
		return service.InstrumentDTO{}, apperrors.New(apperrors.CodeNotFound, "not found")
	}
	return service.InstrumentDTO{ID: "NSE-SIM:RELIANCE", ExchangeID: "NSE-SIM", Symbol: symbol, Currency: "INR", BasePriceMinor: 294500, BasePrice: "2945.00"}, nil
}

func (s *stubMarketRepo) GetQuote(_ context.Context, _, symbol string) (service.QuoteDTO, error) {
	return service.QuoteDTO{
		ExchangeID: "NSE-SIM", Symbol: symbol, Currency: "INR",
		LastPriceMinor: 294550, LastPrice: "2945.50",
		BidPriceMinor: 294500, BidPrice: "2945.00",
		AskPriceMinor: 294600, AskPrice: "2946.00",
		PriceChangeMinor: 50, PriceChange: "0.50", ChangePercent: "0.02%",
		Volume: 1200, SimulationTime: time.Now().UTC(),
	}, nil
}

func (s *stubMarketRepo) GetQuoteHistory(_ context.Context, q service.HistoryQuery) ([]service.QuoteDTO, int, error) {
	item, _ := s.GetQuote(context.Background(), "NSE-SIM", q.Symbol)
	return []service.QuoteDTO{item}, 1, nil
}

func (s *stubMarketRepo) GetCandles(_ context.Context, q service.HistoryQuery) ([]service.CandleDTO, error) {
	if q.Interval == "bad" {
		return nil, apperrors.New(apperrors.CodeInvalidArgument, "bad interval")
	}
	iv := q.Interval
	if iv == "" {
		iv = "1m"
	}
	return []service.CandleDTO{{ExchangeID: "NSE-SIM", Symbol: q.Symbol, Interval: iv, CloseMinor: 294550, Close: "2945.50"}}, nil
}

func (s *stubMarketRepo) GetOrderBook(_ context.Context, _, symbol string, _ int) (service.OrderBookDTO, error) {
	return service.OrderBookDTO{
		ExchangeID: "NSE-SIM", Symbol: symbol, Currency: "INR",
		Bids: []service.OrderBookLevelDTO{{PriceMinor: 294500, Price: "2945.00", Quantity: 100, IsSynthetic: true}},
		Asks: []service.OrderBookLevelDTO{{PriceMinor: 294600, Price: "2946.00", Quantity: 100, IsSynthetic: true}},
	}, nil
}

func (s *stubMarketRepo) GetSessions(context.Context, string) ([]service.MarketSessionDTO, error) {
	return []service.MarketSessionDTO{{ExchangeID: "NSE-SIM", State: "OPEN"}}, nil
}

type fakeStreamServer struct {
	grpc.ServerStream
	ctx  context.Context
	sent []*marketv1.StreamQuotesResponse
}

func (f *fakeStreamServer) Context() context.Context { return f.ctx }
func (f *fakeStreamServer) Send(m *marketv1.StreamQuotesResponse) error {
	f.sent = append(f.sent, m)
	return nil
}

func TestMarketDataRESTAndGRPC(t *testing.T) {
	repo := &stubMarketRepo{}
	broadcaster := stream.NewBroadcaster(16)
	h := NewHTTPHandler(repo)
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	handler := RequestIDMiddleware(mux)

	paths := []struct {
		path string
		code int
	}{
		{"/api/v1/market/exchanges", http.StatusOK},
		{"/api/v1/market/instruments", http.StatusOK},
		{"/api/v1/market/instruments/RELIANCE", http.StatusOK},
		{"/api/v1/market/instruments/UNKNOWN", http.StatusNotFound},
		{"/api/v1/market/quotes/RELIANCE", http.StatusOK},
		{"/api/v1/market/quotes/RELIANCE/history?limit=10&offset=0&from=2026-12-01T00:00:00Z", http.StatusOK},
		{"/api/v1/market/quotes/RELIANCE/history?from=not-a-time", http.StatusBadRequest},
		{"/api/v1/market/quotes/RELIANCE/history?from=2026-12-02T00:00:00Z&to=2026-12-01T00:00:00Z", http.StatusBadRequest},
		{"/api/v1/market/candles/RELIANCE?interval=30m", http.StatusOK},
		{"/api/v1/market/candles/RELIANCE?interval=bad", http.StatusBadRequest},
		{"/api/v1/market/orderbook/RELIANCE?depth=5", http.StatusOK},
		{"/api/v1/market/orderbook/RELIANCE?depth=99", http.StatusBadRequest},
		{"/api/v1/market/sessions", http.StatusOK},
	}

	for _, tc := range paths {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.code {
			t.Fatalf("GET %s expected %d, got %d (%s)", tc.path, tc.code, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("X-Request-ID") == "" {
			t.Fatalf("expected X-Request-ID header on %s", tc.path)
		}
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/market/quotes/RELIANCE", nil))
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	quoteMap := payload["quote"].(map[string]any)
	if quoteMap["last_price"] != "2945.50" || quoteMap["change_percent"] != "0.02%" {
		t.Fatalf("unexpected quote payload: %+v", quoteMap)
	}

	grpcSrv := NewGRPCServer(repo, broadcaster)
	gResp, err := grpcSrv.GetQuote(context.Background(), &marketv1.GetQuoteRequest{ExchangeId: "NSE-SIM", Symbol: "RELIANCE"})
	if err != nil || gResp.GetQuote().GetLastPrice().GetMinorUnits() != 294550 {
		t.Fatalf("unexpected gRPC quote response: %+v err=%v", gResp, err)
	}

	histResp, err := grpcSrv.GetHistoricalData(context.Background(), &marketv1.GetHistoricalDataRequest{ExchangeId: "NSE-SIM", Symbol: "RELIANCE", Interval: "30m", Limit: 5})
	if err != nil || len(histResp.GetQuotes()) != 1 || len(histResp.GetCandles()) != 1 {
		t.Fatalf("unexpected GetHistoricalData response: %+v err=%v", histResp, err)
	}

	// Test StreamQuotes gRPC server streaming
	streamCtx, cancel := context.WithCancel(context.Background())
	fakeSrv := &fakeStreamServer{ctx: streamCtx}
	done := make(chan error, 1)
	go func() {
		done <- grpcSrv.StreamQuotes(&marketv1.StreamQuotesRequest{InstrumentIds: []string{"NSE-SIM:RELIANCE"}}, fakeSrv)
	}()
	time.Sleep(50 * time.Millisecond)
	broadcaster.Publish(&marketv1.StreamQuotesResponse{
		EventType: "quote.updated", EventId: "e1", InstrumentId: "NSE-SIM:RELIANCE", Sequence: 1,
		Timestamp: timestamppb.Now(),
		Quote:     &marketv1.Quote{ExchangeId: "NSE-SIM", Symbol: "RELIANCE", LastPrice: &commonv1.Money{Currency: "INR", MinorUnits: 295000, Scale: 2}},
	})
	broadcaster.Publish(&marketv1.StreamQuotesResponse{
		EventType: "quote.updated", EventId: "e2", InstrumentId: "US-SIM:AAPL", Sequence: 1,
	})
	time.Sleep(50 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("StreamQuotes failed: %v", err)
	}
	if len(fakeSrv.sent) != 1 || fakeSrv.sent[0].GetInstrumentId() != "NSE-SIM:RELIANCE" {
		t.Fatalf("expected 1 filtered StreamQuotes event, got %+v", fakeSrv.sent)
	}
}
