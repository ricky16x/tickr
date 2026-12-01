package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tickr/apps/market-simulation/market-admin-service/internal/auth"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type stubControlClient struct {
	status   string
	scenario string
	speed    float64
	shocks   int32
}

func (s *stubControlClient) resp() *marketv1.SimulationStatusResponse {
	return &marketv1.SimulationStatusResponse{
		Status: s.status, SpeedMultiplier: s.speed, TickIntervalMs: 250,
		ActiveScenario: s.scenario, PrngSeed: 42026, TickSequence: 10,
		LogicalTime: timestamppb.New(time.Now().UTC()), ActiveInstruments: 16,
	}
}

func (s *stubControlClient) GetSimulationStatus(context.Context, *marketv1.GetSimulationStatusRequest, ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	return s.resp(), nil
}
func (s *stubControlClient) StartSimulation(context.Context, *marketv1.StartSimulationRequest, ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.status = "RUNNING"
	return s.resp(), nil
}
func (s *stubControlClient) StopSimulation(context.Context, *marketv1.StopSimulationRequest, ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.status = "STOPPED"
	return s.resp(), nil
}
func (s *stubControlClient) PauseSimulation(context.Context, *marketv1.PauseSimulationRequest, ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.status = "PAUSED"
	return s.resp(), nil
}
func (s *stubControlClient) ResumeSimulation(context.Context, *marketv1.ResumeSimulationRequest, ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.status = "RUNNING"
	return s.resp(), nil
}
func (s *stubControlClient) SetSimulationSpeed(_ context.Context, in *marketv1.SetSimulationSpeedRequest, _ ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.speed = in.GetSpeedMultiplier()
	return s.resp(), nil
}
func (s *stubControlClient) SetMarketScenario(_ context.Context, in *marketv1.SetMarketScenarioRequest, _ ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.scenario = in.GetScenario()
	return s.resp(), nil
}
func (s *stubControlClient) ApplyPriceShock(_ context.Context, in *marketv1.ApplyPriceShockRequest, _ ...grpc.CallOption) (*marketv1.ApplyPriceShockResponse, error) {
	s.shocks += in.GetShockBps()
	return &marketv1.ApplyPriceShockResponse{AffectedInstruments: 1, LogicalTime: timestamppb.Now()}, nil
}
func (s *stubControlClient) ResetSimulation(context.Context, *marketv1.ResetSimulationRequest, ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error) {
	s.status = "STOPPED"
	return s.resp(), nil
}

type stubInstClient struct{}

func (s *stubInstClient) UpdateInstrumentConfig(_ context.Context, in *marketv1.UpdateInstrumentConfigRequest, _ ...grpc.CallOption) (*marketv1.UpdateInstrumentConfigResponse, error) {
	return &marketv1.UpdateInstrumentConfigResponse{
		Instrument: &marketv1.Instrument{
			Id: in.GetInstrumentId(), TradingStatus: in.GetTradingStatus(), VolatilityAnnualBps: in.GetVolatilityAnnualBps(),
		},
	}, nil
}

func TestAdminEndpointsAuthAndRouting(t *testing.T) {
	ctrl := &stubControlClient{status: "STOPPED", scenario: "NORMAL", speed: 1.0}
	h := NewAdminHandler(ctrl, &stubInstClient{})
	mux := http.NewServeMux()
	h.RegisterRoutes(mux, auth.Middleware(auth.Config{APIKey: "dev-key"}))

	// Unauthenticated blocked
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/admin/simulation/start", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without credentials, got %d", rec.Code)
	}

	do := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("X-Admin-API-Key", "dev-key")
		r := httptest.NewRecorder()
		mux.ServeHTTP(r, req)
		return r
	}

	if r := do(http.MethodGet, "/api/v1/admin/simulation/status", ""); r.Code != http.StatusOK {
		t.Fatalf("status failed: %d", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/admin/simulation/start", ""); r.Code != http.StatusOK || ctrl.status != "RUNNING" {
		t.Fatalf("start failed: code=%d status=%s", r.Code, ctrl.status)
	}
	if r := do(http.MethodPut, "/api/v1/admin/simulation/speed", `{"speed_multiplier":4}`); r.Code != http.StatusOK || ctrl.speed != 4 {
		t.Fatalf("speed failed: code=%d speed=%v", r.Code, ctrl.speed)
	}
	if r := do(http.MethodPost, "/api/v1/admin/simulation/scenario", `{"scenario":"BULL_MARKET"}`); r.Code != http.StatusOK || ctrl.scenario != "BULL_MARKET" {
		t.Fatalf("scenario failed: code=%d scenario=%s", r.Code, ctrl.scenario)
	}
	if r := do(http.MethodPost, "/api/v1/admin/simulation/shock", `{"exchange_id":"NSE-SIM","symbol":"RELIANCE","shock_bps":-300}`); r.Code != http.StatusOK || ctrl.shocks != -300 {
		t.Fatalf("shock failed: code=%d shocks=%d", r.Code, ctrl.shocks)
	}
	if r := do(http.MethodPut, "/api/v1/admin/simulation/instruments/RELIANCE", `{"trading_status":"HALTED"}`); r.Code != http.StatusOK {
		t.Fatalf("instrument update failed: %d", r.Code)
	}
	if r := do(http.MethodPost, "/api/v1/admin/simulation/reset", `{}`); r.Code != http.StatusOK || ctrl.status != "STOPPED" {
		t.Fatalf("reset failed: code=%d status=%s", r.Code, ctrl.status)
	}
}
