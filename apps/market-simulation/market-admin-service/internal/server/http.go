// Package server implements the protected /api/v1/admin/simulation/* HTTP handlers.
package server

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ControlClient defines the market-engine gRPC methods consumed by market-admin-service.
type ControlClient interface {
	GetSimulationStatus(ctx context.Context, in *marketv1.GetSimulationStatusRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	StartSimulation(ctx context.Context, in *marketv1.StartSimulationRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	StopSimulation(ctx context.Context, in *marketv1.StopSimulationRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	PauseSimulation(ctx context.Context, in *marketv1.PauseSimulationRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	ResumeSimulation(ctx context.Context, in *marketv1.ResumeSimulationRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	SetSimulationSpeed(ctx context.Context, in *marketv1.SetSimulationSpeedRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	SetMarketScenario(ctx context.Context, in *marketv1.SetMarketScenarioRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
	ApplyPriceShock(ctx context.Context, in *marketv1.ApplyPriceShockRequest, opts ...grpc.CallOption) (*marketv1.ApplyPriceShockResponse, error)
	ResetSimulation(ctx context.Context, in *marketv1.ResetSimulationRequest, opts ...grpc.CallOption) (*marketv1.SimulationStatusResponse, error)
}

// InstrumentClient defines the instrument-service gRPC methods consumed by market-admin-service.
type InstrumentClient interface {
	UpdateInstrumentConfig(ctx context.Context, in *marketv1.UpdateInstrumentConfigRequest, opts ...grpc.CallOption) (*marketv1.UpdateInstrumentConfigResponse, error)
}

// AdminHandler handles protected administrative market control requests.
type AdminHandler struct {
	control     ControlClient
	instruments InstrumentClient
}

// NewAdminHandler constructs an AdminHandler.
func NewAdminHandler(control ControlClient, instruments InstrumentClient) *AdminHandler {
	return &AdminHandler{control: control, instruments: instruments}
}

// RegisterRoutes mounts the protected admin endpoints onto mux (wrapped by authMiddleware).
func (h *AdminHandler) RegisterRoutes(mux *http.ServeMux, authMiddleware func(http.Handler) http.Handler) {
	wrap := func(fn http.HandlerFunc) http.Handler {
		return authMiddleware(fn)
	}
	mux.Handle("GET /api/v1/admin/simulation/status", wrap(h.getStatus))
	mux.Handle("POST /api/v1/admin/simulation/start", wrap(h.start))
	mux.Handle("POST /api/v1/admin/simulation/stop", wrap(h.stop))
	mux.Handle("POST /api/v1/admin/simulation/pause", wrap(h.pause))
	mux.Handle("POST /api/v1/admin/simulation/resume", wrap(h.resume))
	mux.Handle("PUT /api/v1/admin/simulation/speed", wrap(h.setSpeed))
	mux.Handle("POST /api/v1/admin/simulation/scenario", wrap(h.setScenario))
	mux.Handle("POST /api/v1/admin/simulation/shock", wrap(h.applyShock))
	mux.Handle("PUT /api/v1/admin/simulation/instruments/{id}", wrap(h.updateInstrument))
	mux.Handle("POST /api/v1/admin/simulation/reset", wrap(h.reset))
}

func (h *AdminHandler) getStatus(w http.ResponseWriter, r *http.Request) {
	resp, err := h.control.GetSimulationStatus(r.Context(), &marketv1.GetSimulationStatusRequest{})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) start(w http.ResponseWriter, r *http.Request) {
	resp, err := h.control.StartSimulation(r.Context(), &marketv1.StartSimulationRequest{})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) stop(w http.ResponseWriter, r *http.Request) {
	resp, err := h.control.StopSimulation(r.Context(), &marketv1.StopSimulationRequest{})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) pause(w http.ResponseWriter, r *http.Request) {
	resp, err := h.control.PauseSimulation(r.Context(), &marketv1.PauseSimulationRequest{})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) resume(w http.ResponseWriter, r *http.Request) {
	resp, err := h.control.ResumeSimulation(r.Context(), &marketv1.ResumeSimulationRequest{})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) setSpeed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SpeedMultiplier float64 `json:"speed_multiplier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	resp, err := h.control.SetSimulationSpeed(r.Context(), &marketv1.SetSimulationSpeedRequest{
		SpeedMultiplier: body.SpeedMultiplier,
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) setScenario(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Scenario string `json:"scenario"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	resp, err := h.control.SetMarketScenario(r.Context(), &marketv1.SetMarketScenarioRequest{
		Scenario: body.Scenario,
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func (h *AdminHandler) applyShock(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ExchangeID string `json:"exchange_id"`
		Symbol     string `json:"symbol"`
		ShockBPS   int32  `json:"shock_bps"`
		Reason     string `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	resp, err := h.control.ApplyPriceShock(r.Context(), &marketv1.ApplyPriceShockRequest{
		ExchangeId: body.ExchangeID,
		Symbol:     body.Symbol,
		ShockBps:   body.ShockBPS,
		Reason:     body.Reason,
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"affected_instruments": resp.GetAffectedInstruments(),
		"logical_time":         resp.GetLogicalTime().AsTime().UTC().Format(time.RFC3339Nano),
	})
}

func (h *AdminHandler) updateInstrument(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var body struct {
		TradingStatus       string `json:"trading_status"`
		VolatilityAnnualBPS int32  `json:"volatility_annual_bps"`
		DriftAnnualBPS      int32  `json:"drift_annual_bps"`
		TickSizeMinor       int64  `json:"tick_size_minor"`
		LotSize             int64  `json:"lot_size"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}
	resp, err := h.instruments.UpdateInstrumentConfig(r.Context(), &marketv1.UpdateInstrumentConfigRequest{
		InstrumentId:        id,
		TradingStatus:       body.TradingStatus,
		VolatilityAnnualBps: body.VolatilityAnnualBPS,
		DriftAnnualBps:      body.DriftAnnualBPS,
		TickSizeMinor:       body.TickSizeMinor,
		LotSize:             body.LotSize,
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	inst := resp.GetInstrument()
	writeJSON(w, http.StatusOK, map[string]any{
		"instrument": map[string]any{
			"id":                    inst.GetId(),
			"exchange_id":           inst.GetExchangeId(),
			"symbol":                inst.GetSymbol(),
			"trading_status":        inst.GetTradingStatus(),
			"volatility_annual_bps": inst.GetVolatilityAnnualBps(),
			"drift_annual_bps":      inst.GetDriftAnnualBps(),
			"tick_size_minor":       inst.GetTickSizeMinor(),
			"lot_size":              inst.GetLotSize(),
		},
	})
}

func (h *AdminHandler) reset(w http.ResponseWriter, r *http.Request) {
	var body struct {
		PRNGSeed int64 `json:"prng_seed"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	resp, err := h.control.ResetSimulation(r.Context(), &marketv1.ResetSimulationRequest{
		PrngSeed: body.PRNGSeed,
	})
	if err != nil {
		writeGRPCError(w, err)
		return
	}
	writeStatus(w, resp)
}

func writeStatus(w http.ResponseWriter, resp *marketv1.SimulationStatusResponse) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":             resp.GetStatus(),
		"speed_multiplier":   resp.GetSpeedMultiplier(),
		"tick_interval_ms":   resp.GetTickIntervalMs(),
		"active_scenario":    resp.GetActiveScenario(),
		"prng_seed":          resp.GetPrngSeed(),
		"tick_sequence":      resp.GetTickSequence(),
		"logical_time":       resp.GetLogicalTime().AsTime().UTC().Format(time.RFC3339Nano),
		"active_instruments": resp.GetActiveInstruments(),
	})
}

func writeGRPCError(w http.ResponseWriter, err error) {
	st, ok := status.FromError(err)
	if !ok {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	switch st.Code() {
	case codes.InvalidArgument:
		writeErr(w, http.StatusBadRequest, st.Message())
	case codes.NotFound:
		writeErr(w, http.StatusNotFound, st.Message())
	case codes.Unauthenticated:
		writeErr(w, http.StatusUnauthorized, st.Message())
	case codes.PermissionDenied:
		writeErr(w, http.StatusForbidden, st.Message())
	case codes.Unavailable:
		writeErr(w, http.StatusServiceUnavailable, st.Message())
	default:
		writeErr(w, http.StatusInternalServerError, st.Message())
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func writeJSON(w http.ResponseWriter, code int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}
