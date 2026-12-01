// Package publisher publishes market simulation events to Kafka and caches snapshots in Redis.
package publisher

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"tickr/apps/market-simulation/market-engine/internal/sim"
	"tickr/pkg/events"
	"tickr/pkg/kafka"
	"tickr/pkg/metrics"
	"tickr/pkg/redis"
)

const (
	TopicPriceTicks        = "market.price.ticks"
	TopicQuotesUpdated     = "market.quotes.updated"
	TopicOrderBookUpdated  = "market.orderbook.updated"
	TopicCandlesGenerated  = "market.candles.generated"
	TopicScenarioChanged   = "market.scenario.changed"
	TopicSessionChanged    = "market.session.changed"

	defaultCacheTTL = 5 * time.Minute
)

// Publisher coordinates Kafka event emission and non-authoritative Redis snapshot caching.
type Publisher struct {
	producer *kafka.Producer
	cache    *redis.Client
	metrics  *metrics.Registry
	log      *slog.Logger
}

// New constructs a Publisher; cache or producer may be nil in degraded/test mode.
func New(producer *kafka.Producer, cache *redis.Client, reg *metrics.Registry, log *slog.Logger) *Publisher {
	if log == nil {
		log = slog.Default()
	}
	return &Publisher{
		producer: producer,
		cache:    cache,
		metrics:  reg,
		log:      log,
	}
}

// PublishBatch emits versioned Kafka events keyed by instrument ID and updates Redis caches.
func (p *Publisher) PublishBatch(ctx context.Context, batch sim.TickBatch) {
	for _, tick := range batch.Ticks {
		if p.metrics != nil {
			p.metrics.MarketTicks.WithLabelValues(tick.ExchangeID).Inc()
		}

		if p.cache != nil {
			quoteKey := fmt.Sprintf("tickr:market:quote:%s:%s", tick.ExchangeID, tick.Symbol)
			if err := p.cache.SetJSON(ctx, quoteKey, tick, defaultCacheTTL); err != nil {
				p.log.Warn("redis quote cache failed (non-fatal)", "key", quoteKey, "error", err)
			}
		}

		if p.producer != nil {
			p.publishEvent(ctx, TopicPriceTicks, tick.InstrumentID, tick.InstrumentID, tick)
			p.publishEvent(ctx, TopicQuotesUpdated, tick.InstrumentID, tick.InstrumentID, tick)
		}
	}

	for _, book := range batch.OrderBooks {
		instID := fmt.Sprintf("%s:%s", book.ExchangeID, book.Symbol)
		if p.cache != nil {
			bookKey := fmt.Sprintf("tickr:market:orderbook:%s:%s", book.ExchangeID, book.Symbol)
			if err := p.cache.SetJSON(ctx, bookKey, book, defaultCacheTTL); err != nil {
				p.log.Warn("redis orderbook cache failed (non-fatal)", "key", bookKey, "error", err)
			}
		}
		if p.producer != nil {
			p.publishEvent(ctx, TopicOrderBookUpdated, instID, instID, book)
		}
	}

	if p.producer != nil {
		for _, candle := range batch.Candles {
			instID := fmt.Sprintf("%s:%s", candle.ExchangeID, candle.Symbol)
			p.publishEvent(ctx, TopicCandlesGenerated, instID, instID, candle)
		}
		for _, sc := range batch.SessionChanges {
			p.publishEvent(ctx, TopicSessionChanged, sc.ExchangeID, sc.ExchangeID, sc)
		}
	}
}

// PublishScenarioChange emits a market.scenario.changed event.
func (p *Publisher) PublishScenarioChange(ctx context.Context, sc sim.ScenarioChange) {
	if p.producer == nil {
		return
	}
	p.publishEvent(ctx, TopicScenarioChanged, "global", "global", sc)
}

func (p *Publisher) publishEvent(ctx context.Context, topic, key, aggregateID string, payload any) {
	env, err := events.NewEnvelope(topic, "v1", aggregateID, "", "", "market-engine", payload)
	if err != nil {
		p.log.Error("failed building event envelope", "topic", topic, "error", err)
		return
	}
	if err := p.producer.Publish(ctx, topic, key, env); err != nil {
		if p.metrics != nil {
			p.metrics.KafkaErrors.WithLabelValues(topic).Inc()
		}
		p.log.Warn("kafka publish failed", "topic", topic, "key", key, "error", err)
		return
	}
	if p.metrics != nil {
		p.metrics.KafkaPublished.WithLabelValues(topic).Inc()
	}
}
