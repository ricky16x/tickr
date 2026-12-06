// Package store implements versioned Redis-cached, PostgreSQL-backed read queries for market-data-api.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/market-simulation/market-data-api/internal/aggregator"
	"tickr/apps/market-simulation/market-data-api/internal/consumer"
	"tickr/apps/market-simulation/market-data-api/internal/service"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/redis"
)

// CacheTTLs configures explicit TTLs per cached market data class.
type CacheTTLs struct {
	Quote      time.Duration
	OrderBook  time.Duration
	Candles    time.Duration
	Instrument time.Duration
}

// PostgresRedisStore serves quotes, order books, and candles from memory/Redis when warm,
// degrading gracefully to authoritative PostgreSQL storage on cache miss or Redis outage.
type PostgresRedisStore struct {
	pool   *pgxpool.Pool
	cache  *redis.Client
	quotes *aggregator.QuoteAggregator
	books  *aggregator.OrderBookManager
	ttls   CacheTTLs
}

// NewPostgresRedisStore constructs a PostgresRedisStore.
func NewPostgresRedisStore(
	pool *pgxpool.Pool,
	cache *redis.Client,
	quotes *aggregator.QuoteAggregator,
	books *aggregator.OrderBookManager,
	ttls CacheTTLs,
) *PostgresRedisStore {
	if ttls.Quote <= 0 {
		ttls.Quote = 5 * time.Minute
	}
	if ttls.OrderBook <= 0 {
		ttls.OrderBook = 5 * time.Minute
	}
	if ttls.Candles <= 0 {
		ttls.Candles = 2 * time.Minute
	}
	if ttls.Instrument <= 0 {
		ttls.Instrument = 10 * time.Minute
	}
	return &PostgresRedisStore{
		pool:   pool,
		cache:  cache,
		quotes: quotes,
		books:  books,
		ttls:   ttls,
	}
}

// InvalidateInstrument deletes cached quote and orderbook entries for an instrument.
func (s *PostgresRedisStore) InvalidateInstrument(ctx context.Context, exchangeID, symbol string) {
	if s.cache == nil {
		return
	}
	_ = s.cache.Delete(ctx,
		fmt.Sprintf("tickr:market:quote:%s:%s", exchangeID, symbol),
		fmt.Sprintf("tickr:market:orderbook:%s:%s", exchangeID, symbol),
	)
}

func (s *PostgresRedisStore) ListExchanges(ctx context.Context) ([]service.ExchangeDTO, error) {
	rows, err := s.pool.Query(ctx, `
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

	var out []service.ExchangeDTO
	for rows.Next() {
		var ex service.ExchangeDTO
		if err := rows.Scan(&ex.ExchangeID, &ex.Name, &ex.Currency, &ex.Timezone, &ex.SessionOpen, &ex.SessionClose, &ex.Status); err != nil {
			return nil, err
		}
		out = append(out, ex)
	}
	return out, rows.Err()
}

func (s *PostgresRedisStore) ListInstruments(ctx context.Context, exchangeID, status string) ([]service.InstrumentDTO, error) {
	ex := strings.ToUpper(strings.TrimSpace(exchangeID))
	st := strings.ToUpper(strings.TrimSpace(status))
	cacheKey := fmt.Sprintf("tickr:market:instruments:%s:%s", ex, st)

	if s.cache != nil {
		var cached consumer.VersionedCacheItem[[]service.InstrumentDTO]
		if err := s.cache.GetJSON(ctx, cacheKey, &cached); err == nil && cached.Version == 1 && len(cached.Data) > 0 {
			return cached.Data, nil
		}
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, exchange_id, symbol, name, sector, currency,
		       tick_size_minor, lot_size, base_price_minor,
		       volatility_annual_bps, drift_annual_bps, trading_status
		FROM instruments
		WHERE ($1 = '' OR exchange_id = $1)
		  AND ($2 = '' OR trading_status = $2)
		ORDER BY exchange_id ASC, symbol ASC`, ex, st)
	if err != nil {
		return nil, fmt.Errorf("query instruments: %w", err)
	}
	defer rows.Close()

	var out []service.InstrumentDTO
	for rows.Next() {
		var inst service.InstrumentDTO
		if err := rows.Scan(
			&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Name, &inst.Sector, &inst.Currency,
			&inst.TickSizeMinor, &inst.LotSize, &inst.BasePriceMinor,
			&inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
		); err != nil {
			return nil, err
		}
		inst.BasePrice = service.FormatMinor(inst.BasePriceMinor)
		out = append(out, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if s.cache != nil && len(out) > 0 {
		_ = s.cache.SetJSON(ctx, cacheKey, consumer.VersionedCacheItem[[]service.InstrumentDTO]{Version: 1, Data: out}, s.ttls.Instrument)
	}
	return out, nil
}

func (s *PostgresRedisStore) GetInstrument(ctx context.Context, exchangeID, symbol string) (service.InstrumentDTO, error) {
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	ex := strings.ToUpper(strings.TrimSpace(exchangeID))
	if sym == "" {
		return service.InstrumentDTO{}, apperrors.New(apperrors.CodeInvalidArgument, "symbol is required")
	}

	var inst service.InstrumentDTO
	err := s.pool.QueryRow(ctx, `
		SELECT id, exchange_id, symbol, name, sector, currency,
		       tick_size_minor, lot_size, base_price_minor,
		       volatility_annual_bps, drift_annual_bps, trading_status
		FROM instruments
		WHERE (id = $1 OR (symbol = $1 AND ($2 = '' OR exchange_id = $2)))
		ORDER BY exchange_id ASC
		LIMIT 1`, sym, ex).Scan(
		&inst.ID, &inst.ExchangeID, &inst.Symbol, &inst.Name, &inst.Sector, &inst.Currency,
		&inst.TickSizeMinor, &inst.LotSize, &inst.BasePriceMinor,
		&inst.VolatilityAnnualBPS, &inst.DriftAnnualBPS, &inst.TradingStatus,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return service.InstrumentDTO{}, apperrors.New(apperrors.CodeNotFound, fmt.Sprintf("instrument %q not found", sym))
	}
	if err != nil {
		return service.InstrumentDTO{}, err
	}
	inst.BasePrice = service.FormatMinor(inst.BasePriceMinor)
	return inst, nil
}

func (s *PostgresRedisStore) GetQuote(ctx context.Context, exchangeID, symbol string) (service.QuoteDTO, error) {
	inst, err := s.GetInstrument(ctx, exchangeID, symbol)
	if err != nil {
		return service.QuoteDTO{}, err
	}

	if s.quotes != nil {
		if agg, ok := s.quotes.Get(inst.ID); ok {
			return quoteFromAggregated(agg, inst.Currency), nil
		}
	}

	if s.cache != nil {
		key := fmt.Sprintf("tickr:market:quote:%s:%s", inst.ExchangeID, inst.Symbol)
		if q, ok := s.readCachedQuote(ctx, key, inst.Currency); ok {
			return q, nil
		}
	}

	var q service.QuoteDTO
	q.ExchangeID = inst.ExchangeID
	q.Symbol = inst.Symbol
	q.Currency = inst.Currency

	err = s.pool.QueryRow(ctx, `
		SELECT price_minor, bid_minor, ask_minor, volume, tick_sequence, scenario_code, logical_time
		FROM price_ticks
		WHERE exchange_id = $1 AND symbol = $2
		ORDER BY tick_sequence DESC
		LIMIT 1`, inst.ExchangeID, inst.Symbol).Scan(
		&q.LastPriceMinor, &q.BidPriceMinor, &q.AskPriceMinor,
		&q.Volume, &q.TickSequence, &q.Scenario, &q.SimulationTime,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		q.LastPriceMinor = inst.BasePriceMinor
		q.BidPriceMinor = inst.BasePriceMinor - inst.TickSizeMinor
		q.AskPriceMinor = inst.BasePriceMinor + inst.TickSizeMinor
		q.Scenario = "NORMAL"
		q.IsStale = true
	} else if err != nil {
		return service.QuoteDTO{}, err
	}

	q.PriceChangeMinor = q.LastPriceMinor - inst.BasePriceMinor
	q.PriceChange = service.FormatMinor(q.PriceChangeMinor)
	q.ChangePercent = formatPct(q.PriceChangeMinor, inst.BasePriceMinor)
	q.LastPrice = service.FormatMinor(q.LastPriceMinor)
	q.BidPrice = service.FormatMinor(q.BidPriceMinor)
	q.AskPrice = service.FormatMinor(q.AskPriceMinor)
	return q, nil
}

func (s *PostgresRedisStore) GetQuoteHistory(ctx context.Context, q service.HistoryQuery) ([]service.QuoteDTO, int, error) {
	inst, err := s.GetInstrument(ctx, q.ExchangeID, q.Symbol)
	if err != nil {
		return nil, 0, err
	}
	limit := clampLimit(q.Limit, 100, 1000)
	offset := maxInt(0, q.Offset)

	var total int
	if err := s.pool.QueryRow(ctx, `
		SELECT COUNT(*)
		FROM price_ticks
		WHERE exchange_id = $1 AND symbol = $2
		  AND ($3::timestamptz IS NULL OR logical_time >= $3)
		  AND ($4::timestamptz IS NULL OR logical_time <= $4)`,
		inst.ExchangeID, inst.Symbol, q.From, q.To,
	).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := s.pool.Query(ctx, `
		SELECT price_minor, bid_minor, ask_minor, volume, tick_sequence, scenario_code, logical_time
		FROM price_ticks
		WHERE exchange_id = $1 AND symbol = $2
		  AND ($3::timestamptz IS NULL OR logical_time >= $3)
		  AND ($4::timestamptz IS NULL OR logical_time <= $4)
		ORDER BY tick_sequence DESC
		LIMIT $5 OFFSET $6`,
		inst.ExchangeID, inst.Symbol, q.From, q.To, limit, offset,
	)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]service.QuoteDTO, 0)
	for rows.Next() {
		var item service.QuoteDTO
		item.ExchangeID = inst.ExchangeID
		item.Symbol = inst.Symbol
		item.Currency = inst.Currency
		if err := rows.Scan(
			&item.LastPriceMinor, &item.BidPriceMinor, &item.AskPriceMinor,
			&item.Volume, &item.TickSequence, &item.Scenario, &item.SimulationTime,
		); err != nil {
			return nil, 0, err
		}
		item.PriceChangeMinor = item.LastPriceMinor - inst.BasePriceMinor
		item.PriceChange = service.FormatMinor(item.PriceChangeMinor)
		item.ChangePercent = formatPct(item.PriceChangeMinor, inst.BasePriceMinor)
		item.LastPrice = service.FormatMinor(item.LastPriceMinor)
		item.BidPrice = service.FormatMinor(item.BidPriceMinor)
		item.AskPrice = service.FormatMinor(item.AskPriceMinor)
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (s *PostgresRedisStore) GetCandles(ctx context.Context, q service.HistoryQuery) ([]service.CandleDTO, error) {
	inst, err := s.GetInstrument(ctx, q.ExchangeID, q.Symbol)
	if err != nil {
		return nil, err
	}
	interval := q.Interval
	if interval == "" {
		interval = "1m"
	}
	switch interval {
	case "1m", "5m", "15m", "30m", "1h", "1d":
	default:
		return nil, apperrors.New(apperrors.CodeInvalidArgument, fmt.Sprintf("unsupported candle interval %q", interval))
	}
	limit := clampLimit(q.Limit, 100, 1000)
	offset := maxInt(0, q.Offset)

	useCache := s.cache != nil && q.From == nil && q.To == nil && offset == 0
	cacheKey := fmt.Sprintf("tickr:market:candles:%s:%s:%s:%d", inst.ExchangeID, inst.Symbol, interval, limit)
	if useCache {
		var cached consumer.VersionedCacheItem[[]service.CandleDTO]
		if err := s.cache.GetJSON(ctx, cacheKey, &cached); err == nil && cached.Version == 1 && len(cached.Data) > 0 {
			return cached.Data, nil
		}
	}

	rows, err := s.pool.Query(ctx, `
		SELECT open_time, open_minor, high_minor, low_minor, close_minor, volume, tick_count
		FROM candles
		WHERE exchange_id = $1 AND symbol = $2 AND interval_code = $3
		  AND ($4::timestamptz IS NULL OR open_time >= $4)
		  AND ($5::timestamptz IS NULL OR open_time <= $5)
		ORDER BY open_time DESC
		LIMIT $6 OFFSET $7`,
		inst.ExchangeID, inst.Symbol, interval, q.From, q.To, limit, offset,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tz := timezoneForExchange(inst.ExchangeID)
	out := make([]service.CandleDTO, 0)
	for rows.Next() {
		var c service.CandleDTO
		c.ExchangeID = inst.ExchangeID
		c.Symbol = inst.Symbol
		c.Currency = inst.Currency
		c.Interval = interval
		if err := rows.Scan(&c.OpenTime, &c.OpenMinor, &c.HighMinor, &c.LowMinor, &c.CloseMinor, &c.Volume, &c.TickCount); err != nil {
			return nil, err
		}
		if _, endAt, err := aggregator.CandleWindow(c.OpenTime, tz, interval); err == nil {
			c.EndTime = endAt
		}
		c.Open = service.FormatMinor(c.OpenMinor)
		c.High = service.FormatMinor(c.HighMinor)
		c.Low = service.FormatMinor(c.LowMinor)
		c.Close = service.FormatMinor(c.CloseMinor)
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if useCache && len(out) > 0 {
		_ = s.cache.SetJSON(ctx, cacheKey, consumer.VersionedCacheItem[[]service.CandleDTO]{Version: 1, Data: out}, s.ttls.Candles)
	}
	return out, nil
}

func (s *PostgresRedisStore) GetOrderBook(ctx context.Context, exchangeID, symbol string, depth int) (service.OrderBookDTO, error) {
	inst, err := s.GetInstrument(ctx, exchangeID, symbol)
	if err != nil {
		return service.OrderBookDTO{}, err
	}
	depth = clampLimit(depth, 5, 20)

	if s.books != nil {
		if snap, ok := s.books.Get(inst.ID); ok {
			return bookFromSnapshot(snap, inst.Currency, depth), nil
		}
	}

	if s.cache != nil {
		key := fmt.Sprintf("tickr:market:orderbook:%s:%s", inst.ExchangeID, inst.Symbol)
		if b, ok := s.readCachedOrderBook(ctx, key, inst.Currency, depth); ok {
			return b, nil
		}
	}

	q, err := s.GetQuote(ctx, inst.ExchangeID, inst.Symbol)
	if err != nil {
		return service.OrderBookDTO{}, err
	}
	return service.OrderBookDTO{
		ExchangeID:     inst.ExchangeID,
		Symbol:         inst.Symbol,
		Currency:       inst.Currency,
		Sequence:       q.TickSequence,
		SimulationTime: q.SimulationTime,
		Bids: []service.OrderBookLevelDTO{
			{PriceMinor: q.BidPriceMinor, Price: q.BidPrice, Quantity: inst.LotSize * 100, IsSynthetic: true},
		},
		Asks: []service.OrderBookLevelDTO{
			{PriceMinor: q.AskPriceMinor, Price: q.AskPrice, Quantity: inst.LotSize * 100, IsSynthetic: true},
		},
	}, nil
}

func (s *PostgresRedisStore) GetSessions(ctx context.Context, exchangeID string) ([]service.MarketSessionDTO, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.exchange_id, m.timezone,
		       TO_CHAR(m.session_open, 'HH24:MI:SS'),
		       TO_CHAR(m.session_close, 'HH24:MI:SS'),
		       ms.state,
		       COALESCE((SELECT sc.logical_time FROM simulation_configs sc WHERE sc.id = 'default'), ms.logical_time)
		FROM market_sessions ms
		JOIN markets m ON m.exchange_id = ms.exchange_id
		WHERE ($1 = '' OR m.exchange_id = $1)
		ORDER BY m.exchange_id ASC`, strings.ToUpper(strings.TrimSpace(exchangeID)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []service.MarketSessionDTO
	for rows.Next() {
		var sess service.MarketSessionDTO
		if err := rows.Scan(&sess.ExchangeID, &sess.Timezone, &sess.SessionOpen, &sess.SessionClose, &sess.State, &sess.LogicalTime); err != nil {
			return nil, err
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

func (s *PostgresRedisStore) readCachedQuote(ctx context.Context, key, currency string) (service.QuoteDTO, bool) {
	var raw json.RawMessage
	if err := s.cache.GetJSON(ctx, key, &raw); err != nil {
		return service.QuoteDTO{}, false
	}
	var env consumer.VersionedCacheItem[aggregator.AggregatedQuote]
	if err := json.Unmarshal(raw, &env); err == nil && env.Version == 1 && env.Data.LastPriceMinor > 0 {
		return quoteFromAggregated(env.Data, currency), true
	}
	// Backwards-compatible support for Phase 2 raw quote cache payload
	var legacy struct {
		ExchangeID   string    `json:"exchange_id"`
		Symbol       string    `json:"symbol"`
		TickSequence int64     `json:"tick_sequence"`
		LogicalTime  time.Time `json:"logical_time"`
		PriceMinor   int64     `json:"price_minor"`
		BidMinor     int64     `json:"bid_minor"`
		AskMinor     int64     `json:"ask_minor"`
		Volume       int64     `json:"volume"`
		Scenario     string    `json:"scenario"`
	}
	if err := json.Unmarshal(raw, &legacy); err == nil && legacy.PriceMinor > 0 {
		return service.QuoteDTO{
			ExchangeID:     legacy.ExchangeID,
			Symbol:         legacy.Symbol,
			Currency:       currency,
			LastPriceMinor: legacy.PriceMinor,
			LastPrice:      service.FormatMinor(legacy.PriceMinor),
			BidPriceMinor:  legacy.BidMinor,
			BidPrice:       service.FormatMinor(legacy.BidMinor),
			AskPriceMinor:  legacy.AskMinor,
			AskPrice:       service.FormatMinor(legacy.AskMinor),
			PriceChange:    "0.00",
			ChangePercent:  "0.00%",
			Volume:         legacy.Volume,
			TickSequence:   legacy.TickSequence,
			Scenario:       legacy.Scenario,
			SimulationTime: legacy.LogicalTime,
		}, true
	}
	return service.QuoteDTO{}, false
}

func (s *PostgresRedisStore) readCachedOrderBook(ctx context.Context, key, currency string, depth int) (service.OrderBookDTO, bool) {
	var raw json.RawMessage
	if err := s.cache.GetJSON(ctx, key, &raw); err != nil {
		return service.OrderBookDTO{}, false
	}
	var env consumer.VersionedCacheItem[aggregator.OrderBookSnapshot]
	if err := json.Unmarshal(raw, &env); err == nil && env.Version == 1 && len(env.Data.Bids) > 0 {
		return bookFromSnapshot(env.Data, currency, depth), true
	}
	var legacy aggregator.OrderBookSnapshot
	if err := json.Unmarshal(raw, &legacy); err == nil && len(legacy.Bids) > 0 {
		return bookFromSnapshot(legacy, currency, depth), true
	}
	return service.OrderBookDTO{}, false
}

func quoteFromAggregated(a aggregator.AggregatedQuote, currency string) service.QuoteDTO {
	if a.Currency != "" {
		currency = a.Currency
	}
	return service.QuoteDTO{
		ExchangeID:       a.ExchangeID,
		Symbol:           a.Symbol,
		Currency:         currency,
		LastPriceMinor:   a.LastPriceMinor,
		LastPrice:        service.FormatMinor(a.LastPriceMinor),
		BidPriceMinor:    a.BidMinor,
		BidPrice:         service.FormatMinor(a.BidMinor),
		AskPriceMinor:    a.AskMinor,
		AskPrice:         service.FormatMinor(a.AskMinor),
		PriceChangeMinor: a.PriceChangeMinor,
		PriceChange:      service.FormatMinor(a.PriceChangeMinor),
		ChangePercent:    a.ChangePercent,
		Volume:           a.Volume,
		TickSequence:     a.TickSequence,
		Scenario:         a.Scenario,
		SimulationTime:   a.SimulationTime,
		IsStale:          a.IsStale,
	}
}

func bookFromSnapshot(b aggregator.OrderBookSnapshot, currency string, depth int) service.OrderBookDTO {
	if b.Currency != "" {
		currency = b.Currency
	}
	out := service.OrderBookDTO{
		ExchangeID:     b.ExchangeID,
		Symbol:         b.Symbol,
		Currency:       currency,
		Sequence:       b.Sequence,
		SimulationTime: b.SimulationTime,
	}
	for i, lvl := range b.Bids {
		if i >= depth {
			break
		}
		out.Bids = append(out.Bids, service.OrderBookLevelDTO{
			PriceMinor: lvl.PriceMinor, Price: service.FormatMinor(lvl.PriceMinor), Quantity: lvl.Quantity, IsSynthetic: true,
		})
	}
	for i, lvl := range b.Asks {
		if i >= depth {
			break
		}
		out.Asks = append(out.Asks, service.OrderBookLevelDTO{
			PriceMinor: lvl.PriceMinor, Price: service.FormatMinor(lvl.PriceMinor), Quantity: lvl.Quantity, IsSynthetic: true,
		})
	}
	return out
}

func formatPct(diff, base int64) string {
	if base <= 0 {
		return "0.00%"
	}
	return fmt.Sprintf("%.2f%%", (float64(diff)/float64(base))*100.0)
}

func timezoneForExchange(exchangeID string) string {
	switch exchangeID {
	case "NSE-SIM":
		return "Asia/Kolkata"
	case "US-SIM":
		return "America/New_York"
	default:
		return "UTC"
	}
}

func clampLimit(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
