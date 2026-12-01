// Package consumer ingests Phase 2 Kafka market topics, updates aggregators and Redis cache,
// and fans out real-time updates while handling retries, deduplication, and DLQ routing.
package consumer

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"tickr/apps/market-simulation/market-data-api/internal/aggregator"
	"tickr/apps/market-simulation/market-data-api/internal/stream"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
	"tickr/pkg/metrics"
	"tickr/pkg/redis"
	commonv1 "tickr/shared/gen/go/common/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const TopicDLQ = "system.deadletter.events"

// MarketTopics lists all Phase 2 market Kafka topics consumed in Phase 3.
var MarketTopics = []string{
	"market.price.ticks",
	"market.quotes.updated",
	"market.orderbook.updated",
	"market.candles.generated",
	"market.scenario.changed",
	"market.session.changed",
}

// Config configures the Kafka market consumer pipeline.
type Config struct {
	MaxRetries int
	QuoteTTL   time.Duration
	BookTTL    time.Duration
	CandleTTL  time.Duration
}

// VersionedCacheItem wraps cached payloads with explicit schema versioning.
type VersionedCacheItem[T any] struct {
	Version int `json:"version"`
	Data    T   `json:"data"`
}

// Processor processes decoded Kafka market envelopes and updates state/cache/streams.
type Processor struct {
	quotes     *aggregator.QuoteAggregator
	candles    *aggregator.CandleAggregator
	books      *aggregator.OrderBookManager
	cache      *redis.Client
	broadcaster *stream.Broadcaster
	dlqProd    *kafka.Producer
	metrics    *metrics.Registry
	log        *slog.Logger
	timezones  map[string]string
	cfg        Config
}

// NewProcessor constructs a Processor. cache and dlqProd may be nil in unit tests or degraded mode.
func NewProcessor(
	quotes *aggregator.QuoteAggregator,
	candles *aggregator.CandleAggregator,
	books *aggregator.OrderBookManager,
	cache *redis.Client,
	broadcaster *stream.Broadcaster,
	dlqProd *kafka.Producer,
	reg *metrics.Registry,
	log *slog.Logger,
	cfg Config,
) *Processor {
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 2
	}
	if cfg.QuoteTTL <= 0 {
		cfg.QuoteTTL = 5 * time.Minute
	}
	if cfg.BookTTL <= 0 {
		cfg.BookTTL = 5 * time.Minute
	}
	if cfg.CandleTTL <= 0 {
		cfg.CandleTTL = 2 * time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	return &Processor{
		quotes:      quotes,
		candles:     candles,
		books:       books,
		cache:       cache,
		broadcaster: broadcaster,
		dlqProd:     dlqProd,
		metrics:     reg,
		log:         log,
		timezones: map[string]string{
			"NSE-SIM": "Asia/Kolkata",
			"US-SIM":  "America/New_York",
		},
		cfg: cfg,
	}
}

// HandleMessage processes a single Kafka event with retry and DLQ fallback.
func (p *Processor) HandleMessage(ctx context.Context, topic, key string, env events.Envelope) error {
	if env.EventVersion != "v1" {
		p.sendDLQ(ctx, topic, key, env, fmt.Errorf("unsupported event version %q", env.EventVersion))
		return nil
	}

	var lastErr error
	for attempt := 0; attempt <= p.cfg.MaxRetries; attempt++ {
		if err := p.processOnce(ctx, topic, env); err != nil {
			lastErr = err
			if attempt < p.cfg.MaxRetries {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt+1) * 50 * time.Millisecond):
				}
				continue
			}
		} else {
			return nil
		}
	}

	p.log.Error("forwarding failed market event to DLQ", "topic", topic, "event_id", env.EventID, "error", lastErr)
	p.sendDLQ(ctx, topic, key, env, lastErr)
	return nil
}

type tickPayload struct {
	InstrumentID string    `json:"instrument_id"`
	ExchangeID   string    `json:"exchange_id"`
	Symbol       string    `json:"symbol"`
	Currency     string    `json:"currency"`
	TickSequence int64     `json:"tick_sequence"`
	LogicalTime  time.Time `json:"logical_time"`
	PriceMinor   int64     `json:"price_minor"`
	BidMinor     int64     `json:"bid_minor"`
	AskMinor     int64     `json:"ask_minor"`
	Volume       int64     `json:"volume"`
	Scenario     string    `json:"scenario"`
}

type orderBookPayload struct {
	ExchangeID     string                        `json:"exchange_id"`
	Symbol         string                        `json:"symbol"`
	Currency       string                        `json:"currency"`
	Bids           []aggregator.SyntheticBookLevel `json:"bids"`
	Asks           []aggregator.SyntheticBookLevel `json:"asks"`
	SimulationTime time.Time                     `json:"simulation_time"`
}

type candlePayload struct {
	ExchangeID string    `json:"exchange_id"`
	Symbol     string    `json:"symbol"`
	Currency   string    `json:"currency"`
	Interval   string    `json:"interval"`
	OpenTime   time.Time `json:"open_time"`
	OpenMinor  int64     `json:"open_minor"`
	HighMinor  int64     `json:"high_minor"`
	LowMinor   int64     `json:"low_minor"`
	CloseMinor int64     `json:"close_minor"`
	Volume     int64     `json:"volume"`
	TickCount  int32     `json:"tick_count"`
}

func (p *Processor) processOnce(ctx context.Context, topic string, env events.Envelope) error {
	switch topic {
	case "market.price.ticks", "market.quotes.updated":
		var payload tickPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return fmt.Errorf("decode tick payload: %w", err)
		}
		if payload.InstrumentID == "" {
			payload.InstrumentID = fmt.Sprintf("%s:%s", payload.ExchangeID, payload.Symbol)
		}
		agg, updated := p.quotes.Apply(aggregator.QuoteUpdate{
			EventID:        env.EventID,
			InstrumentID:   payload.InstrumentID,
			ExchangeID:     payload.ExchangeID,
			Symbol:         payload.Symbol,
			Currency:       payload.Currency,
			PriceMinor:     payload.PriceMinor,
			BidMinor:       payload.BidMinor,
			AskMinor:       payload.AskMinor,
			Volume:         payload.Volume,
			TickSequence:   payload.TickSequence,
			Scenario:       payload.Scenario,
			SimulationTime: payload.LogicalTime,
		})
		if !updated {
			return nil
		}
		if p.cache != nil {
			key := fmt.Sprintf("tickr:market:quote:%s:%s", agg.ExchangeID, agg.Symbol)
			if err := p.cache.SetJSON(ctx, key, VersionedCacheItem[aggregator.AggregatedQuote]{Version: 1, Data: agg}, p.cfg.QuoteTTL); err != nil {
				p.log.Warn("redis cache update failed (non-fatal)", "key", key, "error", err)
			}
		}
		if p.broadcaster != nil {
			p.broadcaster.Publish(&marketv1.StreamQuotesResponse{
				EventType:    "quote.updated",
				EventId:      env.EventID,
				InstrumentId: agg.InstrumentID,
				Sequence:     agg.TickSequence,
				Timestamp:    timestamppb.New(agg.SimulationTime),
				Quote: &marketv1.Quote{
					ExchangeId:     agg.ExchangeID,
					Symbol:         agg.Symbol,
					LastPrice:      &commonv1.Money{Currency: agg.Currency, MinorUnits: agg.LastPriceMinor, Scale: 2},
					BidPrice:       &commonv1.Money{Currency: agg.Currency, MinorUnits: agg.BidMinor, Scale: 2},
					AskPrice:       &commonv1.Money{Currency: agg.Currency, MinorUnits: agg.AskMinor, Scale: 2},
					Volume:         agg.Volume,
					TickSequence:   agg.TickSequence,
					Scenario:       agg.Scenario,
					SimulationTime: timestamppb.New(agg.SimulationTime),
					PriceChange:    &commonv1.Money{Currency: agg.Currency, MinorUnits: agg.PriceChangeMinor, Scale: 2},
					ChangePercent:  agg.ChangePercent,
					IsStale:        agg.IsStale,
				},
			})
		}

	case "market.orderbook.updated":
		var payload orderBookPayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return fmt.Errorf("decode orderbook payload: %w", err)
		}
		instID := fmt.Sprintf("%s:%s", payload.ExchangeID, payload.Symbol)
		snap, ok := p.books.Apply(aggregator.OrderBookSnapshot{
			InstrumentID:   instID,
			ExchangeID:     payload.ExchangeID,
			Symbol:         payload.Symbol,
			Currency:       payload.Currency,
			Bids:           payload.Bids,
			Asks:           payload.Asks,
			SimulationTime: payload.SimulationTime,
		})
		if !ok {
			return nil
		}
		if p.cache != nil {
			key := fmt.Sprintf("tickr:market:orderbook:%s:%s", snap.ExchangeID, snap.Symbol)
			if err := p.cache.SetJSON(ctx, key, VersionedCacheItem[aggregator.OrderBookSnapshot]{Version: 1, Data: snap}, p.cfg.BookTTL); err != nil {
				p.log.Warn("redis orderbook cache failed (non-fatal)", "key", key, "error", err)
			}
		}
		if p.broadcaster != nil {
			bids := make([]*marketv1.OrderBookLevel, 0, len(snap.Bids))
			for _, b := range snap.Bids {
				bids = append(bids, &marketv1.OrderBookLevel{
					Price: &commonv1.Money{Currency: snap.Currency, MinorUnits: b.PriceMinor, Scale: 2}, Quantity: b.Quantity, IsSynthetic: true,
				})
			}
			asks := make([]*marketv1.OrderBookLevel, 0, len(snap.Asks))
			for _, a := range snap.Asks {
				asks = append(asks, &marketv1.OrderBookLevel{
					Price: &commonv1.Money{Currency: snap.Currency, MinorUnits: a.PriceMinor, Scale: 2}, Quantity: a.Quantity, IsSynthetic: true,
				})
			}
			p.broadcaster.Publish(&marketv1.StreamQuotesResponse{
				EventType:    "orderbook.updated",
				EventId:      env.EventID,
				InstrumentId: snap.InstrumentID,
				Timestamp:    timestamppb.New(snap.SimulationTime),
				Orderbook: &marketv1.GetOrderBookResponse{
					ExchangeId:     snap.ExchangeID,
					Symbol:         snap.Symbol,
					Bids:           bids,
					Asks:           asks,
					SimulationTime: timestamppb.New(snap.SimulationTime),
				},
			})
		}

	case "market.candles.generated":
		var payload candlePayload
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return fmt.Errorf("decode candle payload: %w", err)
		}
		instID := fmt.Sprintf("%s:%s", payload.ExchangeID, payload.Symbol)
		tz := p.timezones[payload.ExchangeID]
		_, endAt, err := aggregator.CandleWindow(payload.OpenTime, tz, payload.Interval)
		if err != nil {
			return err
		}
		if p.broadcaster != nil {
			p.broadcaster.Publish(&marketv1.StreamQuotesResponse{
				EventType:    "candle.updated",
				EventId:      env.EventID,
				InstrumentId: instID,
				Interval:     payload.Interval,
				Timestamp:    timestamppb.New(payload.OpenTime),
				Candle: &marketv1.Candle{
					OpenTime:  timestamppb.New(payload.OpenTime),
					EndTime:   timestamppb.New(endAt),
					Open:      &commonv1.Money{Currency: payload.Currency, MinorUnits: payload.OpenMinor, Scale: 2},
					High:      &commonv1.Money{Currency: payload.Currency, MinorUnits: payload.HighMinor, Scale: 2},
					Low:       &commonv1.Money{Currency: payload.Currency, MinorUnits: payload.LowMinor, Scale: 2},
					Close:     &commonv1.Money{Currency: payload.Currency, MinorUnits: payload.CloseMinor, Scale: 2},
					Volume:    payload.Volume,
					TickCount: payload.TickCount,
				},
			})
		}

	case "market.scenario.changed", "market.session.changed":
		if p.broadcaster != nil {
			p.broadcaster.Publish(&marketv1.StreamQuotesResponse{
				EventType:    topic,
				EventId:      env.EventID,
				InstrumentId: env.AggregateID,
				Timestamp:    timestamppb.New(env.EventTimestamp),
			})
		}
	}
	return nil
}

func (p *Processor) sendDLQ(ctx context.Context, topic, key string, orig events.Envelope, cause error) {
	if p.dlqProd == nil {
		return
	}
	dlqEnv, err := events.NewEnvelope(
		TopicDLQ,
		"v1",
		orig.AggregateID,
		orig.CorrelationID,
		orig.EventID,
		"market-data-api",
		map[string]any{
			"source_topic": topic,
			"source_key":   key,
			"error":        cause.Error(),
			"original":     orig,
		},
	)
	if err != nil {
		return
	}
	_ = p.dlqProd.Publish(ctx, TopicDLQ, key, dlqEnv)
}
