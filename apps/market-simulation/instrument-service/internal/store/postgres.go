// Package store provides PostgreSQL persistence for exchanges, instruments, and market sessions.
package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/market-simulation/instrument-service/internal/domain"
	apperrors "tickr/pkg/errors"
)

// Repository defines persistence operations owned by instrument-service.
type Repository interface {
	ListExchanges(ctx context.Context) ([]domain.Exchange, error)
	ListInstruments(ctx context.Context, exchangeID, tradingStatus string) ([]domain.Instrument, error)
	GetInstrument(ctx context.Context, exchangeID, symbol string) (domain.Instrument, error)
	UpdateInstrumentConfig(ctx context.Context, params domain.UpdateInstrumentParams) (domain.Instrument, error)
	GetSessions(ctx context.Context, exchangeID string) ([]domain.MarketSession, error)
}

// PostgresRepository implements Repository against tickr_market_sim.
type PostgresRepository struct {
	pool *pgxpool.Pool
}

// NewPostgresRepository creates a PostgresRepository backed by pool.
func NewPostgresRepository(pool *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{pool: pool}
}

func (r *PostgresRepository) ListExchanges(ctx context.Context) ([]domain.Exchange, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT exchange_id, name, currency, timezone,
		       TO_CHAR(session_open, 'HH24:MI:SS'),
		       TO_CHAR(session_close, 'HH24:MI:SS'),
		       status
		FROM markets
		ORDER BY exchange_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("query markets: %w", err)
	}
	defer rows.Close()

	var out []domain.Exchange
	for rows.Next() {
		var ex domain.Exchange
		if err := rows.Scan(
			&ex.ExchangeID, &ex.Name, &ex.Currency, &ex.Timezone,
			&ex.SessionOpen, &ex.SessionClose, &ex.Status,
		); err != nil {
			return nil, fmt.Errorf("scan market: %w", err)
		}
		out = append(out, ex)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) ListInstruments(ctx context.Context, exchangeID, tradingStatus string) ([]domain.Instrument, error) {
	query := `
		SELECT id, exchange_id, symbol, name, sector, currency,
		       tick_size_minor, lot_size, base_price_minor,
		       volatility_annual_bps, drift_annual_bps, trading_status
		FROM instruments
		WHERE ($1 = '' OR exchange_id = $1)
		  AND ($2 = '' OR trading_status = $2)
		ORDER BY exchange_id ASC, symbol ASC`

	rows, err := r.pool.Query(ctx, query, strings.TrimSpace(exchangeID), strings.TrimSpace(tradingStatus))
	if err != nil {
		return nil, fmt.Errorf("query instruments: %w", err)
	}
	defer rows.Close()

	var out []domain.Instrument
	for rows.Next() {
		var inst domain.Instrument
		if err := rows.Scan(
			&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Name, &inst.Sector, &inst.Currency,
			&inst.TickSizeMinor, &inst.LotSize, &inst.BasePriceMinor,
			&inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
		); err != nil {
			return nil, fmt.Errorf("scan instrument: %w", err)
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) GetInstrument(ctx context.Context, exchangeID, symbol string) (domain.Instrument, error) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	exchangeID = strings.ToUpper(strings.TrimSpace(exchangeID))
	if symbol == "" {
		return domain.Instrument{}, apperrors.New(apperrors.CodeInvalidArgument, "symbol is required")
	}

	query := `
		SELECT id, exchange_id, symbol, name, sector, currency,
		       tick_size_minor, lot_size, base_price_minor,
		       volatility_annual_bps, drift_annual_bps, trading_status
		FROM instruments
		WHERE (id = $1 OR (symbol = $1 AND ($2 = '' OR exchange_id = $2)))
		ORDER BY exchange_id ASC
		LIMIT 1`

	var inst domain.Instrument
	err := r.pool.QueryRow(ctx, query, symbol, exchangeID).Scan(
		&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Name, &inst.Sector, &inst.Currency,
		&inst.TickSizeMinor, &inst.LotSize, &inst.BasePriceMinor,
		&inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Instrument{}, apperrors.New(apperrors.CodeNotFound, fmt.Sprintf("instrument %q not found", symbol))
	}
	if err != nil {
		return domain.Instrument{}, fmt.Errorf("query instrument %q: %w", symbol, err)
	}
	return inst, nil
}

func (r *PostgresRepository) UpdateInstrumentConfig(ctx context.Context, params domain.UpdateInstrumentParams) (domain.Instrument, error) {
	id := strings.TrimSpace(params.InstrumentID)
	if id == "" {
		return domain.Instrument{}, apperrors.New(apperrors.CodeInvalidArgument, "instrument_id is required")
	}

	query := `
		UPDATE instruments
		SET trading_status = COALESCE(NULLIF($2, ''), trading_status),
		    volatility_annual_bps = CASE WHEN $3 > 0 THEN $3 ELSE volatility_annual_bps END,
		    drift_annual_bps = CASE WHEN $4 <> 0 THEN $4 ELSE drift_annual_bps END,
		    tick_size_minor = CASE WHEN $5 > 0 THEN $5 ELSE tick_size_minor END,
		    lot_size = CASE WHEN $6 > 0 THEN $6 ELSE lot_size END,
		    updated_at = NOW()
		WHERE id = $1 OR symbol = UPPER($1)
		RETURNING id, exchange_id, symbol, name, sector, currency,
		          tick_size_minor, lot_size, base_price_minor,
		          volatility_annual_bps, drift_annual_bps, trading_status`

	var inst domain.Instrument
	err := r.pool.QueryRow(ctx, query,
		id,
		strings.ToUpper(strings.TrimSpace(params.TradingStatus)),
		params.VolatilityAnnualBPS,
		params.DriftAnnualBPS,
		params.TickSizeMinor,
		params.LotSize,
	).Scan(
		&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Name, &inst.Sector, &inst.Currency,
		&inst.TickSizeMinor, &inst.LotSize, &inst.BasePriceMinor,
		&inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Instrument{}, apperrors.New(apperrors.CodeNotFound, fmt.Sprintf("instrument %q not found", id))
	}
	if err != nil {
		return domain.Instrument{}, fmt.Errorf("update instrument %q: %w", id, err)
	}
	return inst, nil
}

func (r *PostgresRepository) GetSessions(ctx context.Context, exchangeID string) ([]domain.MarketSession, error) {
	query := `
		SELECT m.exchange_id, m.timezone,
		       TO_CHAR(m.session_open, 'HH24:MI:SS'),
		       TO_CHAR(m.session_close, 'HH24:MI:SS'),
		       ms.state, ms.logical_time
		FROM market_sessions ms
		JOIN markets m ON m.exchange_id = ms.exchange_id
		WHERE ($1 = '' OR m.exchange_id = $1)
		ORDER BY m.exchange_id ASC`

	rows, err := r.pool.Query(ctx, query, strings.ToUpper(strings.TrimSpace(exchangeID)))
	if err != nil {
		return nil, fmt.Errorf("query market sessions: %w", err)
	}
	defer rows.Close()

	var out []domain.MarketSession
	for rows.Next() {
		var s domain.MarketSession
		if err := rows.Scan(
			&s.ExchangeID, &s.Timezone, &s.SessionOpen, &s.SessionClose, &s.State, &s.LogicalTime,
		); err != nil {
			return nil, fmt.Errorf("scan market session: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
