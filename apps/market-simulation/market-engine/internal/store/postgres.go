// Package store handles PostgreSQL persistence and restart recovery for market-engine.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/market-simulation/market-engine/internal/sim"
	"tickr/pkg/database"
)

// PersistedState contains everything needed to initialize or recover market-engine on startup.
type PersistedState struct {
	Config      sim.EngineConfig
	Status      sim.Status
	Exchanges   []sim.ExchangeSpec
	Instruments []sim.InstrumentSpec
}

// PostgresStore persists ticks, candles, simulation config, sessions, and audit events.
type PostgresStore struct {
	pool *pgxpool.Pool
	opMu sync.Mutex
}

// NewPostgresStore constructs a PostgresStore backed by pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// LoadState reads exchanges, instruments, simulation_configs, and the latest known price per instrument.
func (s *PostgresStore) LoadState(ctx context.Context, tickIntervalFallback time.Duration) (PersistedState, error) {
	var out PersistedState

	var statusStr, scenStr string
	var tickMS int64
	err := s.pool.QueryRow(ctx, `
		SELECT status, speed_multiplier, tick_interval_ms, active_scenario, prng_seed, tick_sequence, logical_time
		FROM simulation_configs
		WHERE id = 'default'`).Scan(
		&statusStr,
		&out.Config.SpeedMultiplier,
		&tickMS,
		&scenStr,
		&out.Config.PRNGSeed,
		&out.Config.TickSequence,
		&out.Config.LogicalTime,
	)
	if err != nil {
		return out, fmt.Errorf("load simulation_configs: %w", err)
	}
	out.Status = sim.Status(statusStr)
	out.Config.ActiveScenario = sim.Scenario(scenStr)
	if tickMS > 0 {
		out.Config.TickInterval = time.Duration(tickMS) * time.Millisecond
	} else {
		out.Config.TickInterval = tickIntervalFallback
	}

	exRows, err := s.pool.Query(ctx, `
		SELECT exchange_id, currency, timezone,
		       TO_CHAR(session_open, 'HH24:MI:SS'),
		       TO_CHAR(session_close, 'HH24:MI:SS'),
		       status
		FROM markets
		ORDER BY exchange_id ASC`)
	if err != nil {
		return out, fmt.Errorf("load markets: %w", err)
	}
	defer exRows.Close()

	for exRows.Next() {
		var ex sim.ExchangeSpec
		if err := exRows.Scan(&ex.ExchangeID, &ex.Currency, &ex.Timezone, &ex.SessionOpen, &ex.SessionClose, &ex.Status); err != nil {
			return out, fmt.Errorf("scan market: %w", err)
		}
		out.Exchanges = append(out.Exchanges, ex)
	}
	if err := exRows.Err(); err != nil {
		return out, err
	}

	// Recover latest price from price_ticks if available; fall back to base_price_minor.
	instRows, err := s.pool.Query(ctx, `
		SELECT i.id, i.exchange_id, i.symbol, i.currency,
		       i.tick_size_minor, i.lot_size, i.base_price_minor,
		       COALESCE(lt.price_minor, i.base_price_minor) AS initial_price_minor,
		       i.volatility_annual_bps, i.drift_annual_bps, i.trading_status
		FROM instruments i
		LEFT JOIN LATERAL (
			SELECT pt.price_minor
			FROM price_ticks pt
			WHERE pt.exchange_id = i.exchange_id AND pt.symbol = i.symbol
			ORDER BY pt.tick_sequence DESC
			LIMIT 1
		) lt ON TRUE
		ORDER BY i.exchange_id ASC, i.symbol ASC`)
	if err != nil {
		return out, fmt.Errorf("load instruments: %w", err)
	}
	defer instRows.Close()

	for instRows.Next() {
		var inst sim.InstrumentSpec
		if err := instRows.Scan(
			&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Currency,
			&inst.TickSizeMinor, &inst.LotSize, &inst.BasePriceMinor,
			&inst.InitialPriceMinor, &inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
		); err != nil {
			return out, fmt.Errorf("scan instrument: %w", err)
		}
		out.Instruments = append(out.Instruments, inst)
	}
	return out, instRows.Err()
}

// LoadInstrumentSpecs reads the current mutable instrument configuration (without last prices).
func (s *PostgresStore) LoadInstrumentSpecs(ctx context.Context) ([]sim.InstrumentSpec, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, exchange_id, symbol, currency, tick_size_minor, lot_size, base_price_minor,
		       volatility_annual_bps, drift_annual_bps, trading_status
		FROM instruments
		ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("load instrument specs: %w", err)
	}
	defer rows.Close()
	var out []sim.InstrumentSpec
	for rows.Next() {
		var inst sim.InstrumentSpec
		if err := rows.Scan(
			&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Currency, &inst.TickSizeMinor, &inst.LotSize,
			&inst.BasePriceMinor, &inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
		); err != nil {
			return nil, fmt.Errorf("scan instrument spec: %w", err)
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

// SaveBatch atomically persists generated ticks, candles, updated simulation config, and session states.
func (s *PostgresStore) SaveBatch(ctx context.Context, snap sim.StatusSnapshot, batch sim.TickBatch) error {
	return s.SaveBatchForGeneration(ctx, snap, batch, nil)
}

// SaveBatchForGeneration persists batch only if currentGen is nil or matches batch.Generation,
// serialized against ResetWithEngine to prevent pre-reset ticks from leaking after TRUNCATE.
func (s *PostgresStore) SaveBatchForGeneration(ctx context.Context, snap sim.StatusSnapshot, batch sim.TickBatch, currentGen func() uint64) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if currentGen != nil && batch.Generation != currentGen() {
		return nil
	}
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		for _, t := range batch.Ticks {
			if _, err := tx.Exec(ctx, `
				INSERT INTO price_ticks (
					tick_id, exchange_id, symbol, tick_sequence, logical_time,
					price_minor, bid_minor, ask_minor, volume, scenario_code
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				ON CONFLICT (exchange_id, symbol, tick_sequence, logical_time) DO NOTHING`,
				t.TickID, t.ExchangeID, t.Symbol, t.TickSequence, t.LogicalTime,
				t.PriceMinor, t.BidMinor, t.AskMinor, t.Volume, string(t.Scenario),
			); err != nil {
				return fmt.Errorf("insert tick %s: %w", t.InstrumentID, err)
			}
		}

		for _, c := range batch.Candles {
			volDelta := c.DeltaVolume
			if volDelta == 0 && c.TickCount == 1 {
				volDelta = c.Volume
			}
			if _, err := tx.Exec(ctx, `
				INSERT INTO candles (
					exchange_id, symbol, interval_code, open_time,
					open_minor, high_minor, low_minor, close_minor, volume, tick_count
				)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
				ON CONFLICT (exchange_id, symbol, interval_code, open_time) DO UPDATE SET
					high_minor = GREATEST(candles.high_minor, EXCLUDED.high_minor),
					low_minor  = LEAST(candles.low_minor, EXCLUDED.low_minor),
					close_minor = EXCLUDED.close_minor,
					volume = candles.volume + EXCLUDED.volume,
					tick_count = candles.tick_count + 1`,
				c.ExchangeID, c.Symbol, c.Interval, c.OpenTime,
				c.OpenMinor, c.HighMinor, c.LowMinor, c.CloseMinor, volDelta, 1,
			); err != nil {
				return fmt.Errorf("upsert candle %s/%s: %w", c.Symbol, c.Interval, err)
			}
		}

		for _, sc := range batch.SessionChanges {
			if _, err := tx.Exec(ctx, `
				UPDATE market_sessions
				SET state = $2, logical_time = $3, updated_at = NOW()
				WHERE exchange_id = $1`,
				sc.ExchangeID, sc.NewState, sc.LogicalTime,
			); err != nil {
				return fmt.Errorf("update session %s: %w", sc.ExchangeID, err)
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE market_sessions
			SET logical_time = $1, updated_at = NOW()`,
			snap.LogicalTime,
		); err != nil {
			return fmt.Errorf("update session clocks: %w", err)
		}

		if _, err := tx.Exec(ctx, `
			UPDATE simulation_configs
			SET status = $1,
			    speed_multiplier = $2,
			    active_scenario = $3,
			    prng_seed = $4,
			    tick_sequence = $5,
			    logical_time = $6,
			    updated_at = NOW()
			WHERE id = 'default'`,
			string(snap.Status), snap.SpeedMultiplier, string(snap.ActiveScenario),
			snap.PRNGSeed, snap.TickSequence, snap.LogicalTime,
		); err != nil {
			return fmt.Errorf("update simulation_configs: %w", err)
		}
		return nil
	})
}

// SyncSessions synchronizes market_sessions rows with the engine's current evaluated session states.
func (s *PostgresStore) SyncSessions(ctx context.Context, sessions map[string]string, logicalTime time.Time) error {
	for exID, state := range sessions {
		if _, err := s.pool.Exec(ctx, `
			INSERT INTO market_sessions (exchange_id, state, logical_time, updated_at)
			VALUES ($1, $2, $3, NOW())
			ON CONFLICT (exchange_id) DO UPDATE SET
				state = EXCLUDED.state,
				logical_time = EXCLUDED.logical_time,
				updated_at = NOW()`,
			exID, state, logicalTime,
		); err != nil {
			return fmt.Errorf("sync session %s: %w", exID, err)
		}
	}
	return nil
}

// SaveConfig persists control-plane simulation state changes (start, stop, pause, speed, scenario, reset).
func (s *PostgresStore) SaveConfig(ctx context.Context, snap sim.StatusSnapshot) error {
	_, err := s.pool.Exec(ctx, `
		UPDATE simulation_configs
		SET status = $1,
		    speed_multiplier = $2,
		    active_scenario = $3,
		    prng_seed = $4,
		    tick_sequence = $5,
		    logical_time = $6,
		    updated_at = NOW()
		WHERE id = 'default'`,
		string(snap.Status), snap.SpeedMultiplier, string(snap.ActiveScenario),
		snap.PRNGSeed, snap.TickSequence, snap.LogicalTime,
	)
	if err != nil {
		return fmt.Errorf("save simulation_configs: %w", err)
	}
	return nil
}

// RecordEvent writes a durable market simulation audit/control event.
func (s *PostgresStore) RecordEvent(ctx context.Context, eventType, exchangeID, symbol, actorID string, payload any, logicalTime time.Time) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal market event payload: %w", err)
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO market_events (event_id, event_type, exchange_id, symbol, actor_id, payload, logical_time)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		uuid.NewString(), eventType, exchangeID, symbol, actorID, raw, logicalTime,
	)
	return err
}

// ResetHistory clears historical ticks/candles when an administrator resets the simulation.
func (s *PostgresStore) ResetHistory(ctx context.Context, snap sim.StatusSnapshot) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.resetHistoryLocked(ctx, snap)
}

// ResetWithEngine atomically resets engine state and truncates Postgres history while serialized against SaveBatchForGeneration.
func (s *PostgresStore) ResetWithEngine(ctx context.Context, resetFn func() sim.StatusSnapshot) (sim.StatusSnapshot, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	snap := resetFn()
	if err := s.resetHistoryLocked(ctx, snap); err != nil {
		return snap, err
	}
	return snap, nil
}

func (s *PostgresStore) resetHistoryLocked(ctx context.Context, snap sim.StatusSnapshot) error {
	return database.WithTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `TRUNCATE TABLE price_ticks, candles`); err != nil {
			return fmt.Errorf("truncate ticks/candles: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			UPDATE simulation_configs
			SET status = $1, speed_multiplier = $2, active_scenario = $3,
			    prng_seed = $4, tick_sequence = $5, logical_time = $6, updated_at = NOW()
			WHERE id = 'default'`,
			string(snap.Status), snap.SpeedMultiplier, string(snap.ActiveScenario),
			snap.PRNGSeed, snap.TickSequence, snap.LogicalTime,
		); err != nil {
			return fmt.Errorf("reset simulation_configs: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE market_sessions SET logical_time = $1, updated_at = NOW()`, snap.LogicalTime); err != nil {
			return fmt.Errorf("reset market_sessions clock: %w", err)
		}
		return nil
	})
}
