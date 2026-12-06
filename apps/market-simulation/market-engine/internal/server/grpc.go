// Package server implements the MarketControlService gRPC server for market-engine.
package server

import (
	"context"

	"tickr/apps/market-simulation/market-engine/internal/sim"
	"tickr/apps/market-simulation/market-engine/internal/store"
	apperrors "tickr/pkg/errors"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ControlGRPCServer implements marketv1.MarketControlServiceServer.
type ControlGRPCServer struct {
	marketv1.UnimplementedMarketControlServiceServer
	runCtx context.Context
	engine *sim.Engine
	store  *store.PostgresStore
}

// NewControlGRPCServer constructs a ControlGRPCServer bound to the service lifecycle context.
func NewControlGRPCServer(runCtx context.Context, engine *sim.Engine, st *store.PostgresStore) *ControlGRPCServer {
	return &ControlGRPCServer{
		runCtx: runCtx,
		engine: engine,
		store:  st,
	}
}

func (s *ControlGRPCServer) GetSimulationStatus(context.Context, *marketv1.GetSimulationStatusRequest) (*marketv1.SimulationStatusResponse, error) {
	return toProtoStatus(s.engine.StatusSnapshot()), nil
}

func (s *ControlGRPCServer) StartSimulation(ctx context.Context, _ *marketv1.StartSimulationRequest) (*marketv1.SimulationStatusResponse, error) {
	snap := s.engine.Start(s.runCtx)
	if s.store != nil {
		if err := s.store.SaveConfig(ctx, snap); err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.RecordEvent(ctx, "SIMULATION_STARTED", "ALL", "", "admin", snap, snap.LogicalTime)
	}
	return toProtoStatus(snap), nil
}

func (s *ControlGRPCServer) StopSimulation(ctx context.Context, _ *marketv1.StopSimulationRequest) (*marketv1.SimulationStatusResponse, error) {
	snap := s.engine.Stop()
	if s.store != nil {
		if err := s.store.SaveConfig(ctx, snap); err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.RecordEvent(ctx, "SIMULATION_STOPPED", "ALL", "", "admin", snap, snap.LogicalTime)
	}
	return toProtoStatus(snap), nil
}

func (s *ControlGRPCServer) PauseSimulation(ctx context.Context, _ *marketv1.PauseSimulationRequest) (*marketv1.SimulationStatusResponse, error) {
	snap := s.engine.Pause()
	if s.store != nil {
		if err := s.store.SaveConfig(ctx, snap); err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.RecordEvent(ctx, "SIMULATION_PAUSED", "ALL", "", "admin", snap, snap.LogicalTime)
	}
	return toProtoStatus(snap), nil
}

func (s *ControlGRPCServer) ResumeSimulation(ctx context.Context, _ *marketv1.ResumeSimulationRequest) (*marketv1.SimulationStatusResponse, error) {
	snap := s.engine.Resume(s.runCtx)
	if s.store != nil {
		if err := s.store.SaveConfig(ctx, snap); err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.RecordEvent(ctx, "SIMULATION_RESUMED", "ALL", "", "admin", snap, snap.LogicalTime)
	}
	return toProtoStatus(snap), nil
}

func (s *ControlGRPCServer) SetSimulationSpeed(ctx context.Context, req *marketv1.SetSimulationSpeedRequest) (*marketv1.SimulationStatusResponse, error) {
	snap, err := s.engine.SetSpeed(req.GetSpeedMultiplier())
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, err.Error()))
	}
	if s.store != nil {
		if err := s.store.SaveConfig(ctx, snap); err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.RecordEvent(ctx, "SIMULATION_SPEED_CHANGED", "ALL", "", "admin", map[string]any{"speed_multiplier": snap.SpeedMultiplier}, snap.LogicalTime)
	}
	return toProtoStatus(snap), nil
}

func (s *ControlGRPCServer) SetMarketScenario(ctx context.Context, req *marketv1.SetMarketScenarioRequest) (*marketv1.SimulationStatusResponse, error) {
	snap, err := s.engine.SetScenario(req.GetScenario())
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, err.Error()))
	}
	if s.store != nil {
		if err := s.store.SaveConfig(ctx, snap); err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.RecordEvent(ctx, "MARKET_SCENARIO_CHANGED", "ALL", "", "admin", map[string]any{"scenario": snap.ActiveScenario}, snap.LogicalTime)
	}
	return toProtoStatus(snap), nil
}

func (s *ControlGRPCServer) ApplyPriceShock(ctx context.Context, req *marketv1.ApplyPriceShockRequest) (*marketv1.ApplyPriceShockResponse, error) {
	affected, logicalTime, err := s.engine.ApplyShock(req.GetExchangeId(), req.GetSymbol(), req.GetShockBps())
	if err != nil {
		return nil, apperrors.ToGRPCError(apperrors.New(apperrors.CodeInvalidArgument, err.Error()))
	}
	if s.store != nil {
		ex := req.GetExchangeId()
		if ex == "" {
			ex = "ALL"
		}
		_ = s.store.RecordEvent(ctx, "PRICE_SHOCK_APPLIED", ex, req.GetSymbol(), "admin", map[string]any{
			"shock_bps":            req.GetShockBps(),
			"reason":               req.GetReason(),
			"affected_instruments": affected,
		}, logicalTime)
	}
	return &marketv1.ApplyPriceShockResponse{
		AffectedInstruments: int32(affected),
		LogicalTime:         timestamppb.New(logicalTime),
	}, nil
}

func (s *ControlGRPCServer) ResetSimulation(ctx context.Context, req *marketv1.ResetSimulationRequest) (*marketv1.SimulationStatusResponse, error) {
	if s.store != nil {
		snap, err := s.store.ResetWithEngine(ctx, func() sim.StatusSnapshot {
			return s.engine.Reset(req.GetPrngSeed())
		})
		if err != nil {
			return nil, apperrors.ToGRPCError(err)
		}
		_ = s.store.SyncSessions(ctx, s.engine.Sessions(), snap.LogicalTime)
		_ = s.store.RecordEvent(ctx, "SIMULATION_RESET", "ALL", "", "admin", snap, snap.LogicalTime)
		return toProtoStatus(snap), nil
	}
	snap := s.engine.Reset(req.GetPrngSeed())
	return toProtoStatus(snap), nil
}

func toProtoStatus(s sim.StatusSnapshot) *marketv1.SimulationStatusResponse {
	return &marketv1.SimulationStatusResponse{
		Status:            string(s.Status),
		SpeedMultiplier:   s.SpeedMultiplier,
		TickIntervalMs:    s.TickIntervalMS,
		ActiveScenario:    string(s.ActiveScenario),
		PrngSeed:          s.PRNGSeed,
		TickSequence:      s.TickSequence,
		LogicalTime:       timestamppb.New(s.LogicalTime),
		ActiveInstruments: int32(s.ActiveInstruments),
	}
}
