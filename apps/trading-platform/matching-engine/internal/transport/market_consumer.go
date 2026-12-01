package transport

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
	"tickr/pkg/events"
)

// MarketTopics consumed by matching-engine to refresh synthetic liquidity and evaluate stop triggers.
var MarketTopics = []string{
	"market.price.ticks",
	"market.orderbook.updated",
}

type marketTickPayload struct {
	InstrumentID string    `json:"instrument_id"`
	ExchangeID   string    `json:"exchange_id"`
	Symbol       string    `json:"symbol"`
	Currency     string    `json:"currency"`
	PriceMinor   int64     `json:"price_minor"`
	LogicalTime  time.Time `json:"logical_time"`
}

type marketBookLevel struct {
	PriceMinor int64 `json:"price_minor"`
	Quantity   int64 `json:"quantity"`
}

type marketBookPayload struct {
	ExchangeID     string            `json:"exchange_id"`
	Symbol         string            `json:"symbol"`
	Currency       string            `json:"currency"`
	Bids           []marketBookLevel `json:"bids"`
	Asks           []marketBookLevel `json:"asks"`
	SimulationTime time.Time         `json:"simulation_time"`
}

// MarketConsumer handles inbound market simulation events and routes them cleanly to instrument actors.
type MarketConsumer struct {
	mgr *actors.Manager
	log *slog.Logger
}

// NewMarketConsumer creates a MarketConsumer bound to mgr.
func NewMarketConsumer(mgr *actors.Manager, log *slog.Logger) *MarketConsumer {
	if log == nil {
		log = slog.Default()
	}
	return &MarketConsumer{mgr: mgr, log: log}
}

// HandleMessage adapts pkg/kafka.Consumer messages into per-instrument actor commands.
func (c *MarketConsumer) HandleMessage(ctx context.Context, topic, _ string, env events.Envelope) error {
	switch topic {
	case "market.price.ticks":
		var tick marketTickPayload
		if err := json.Unmarshal(env.Payload, &tick); err != nil {
			c.log.Warn("ignoring invalid market.price.ticks payload", "event_id", env.EventID, "error", err)
			return nil
		}
		instID := tick.InstrumentID
		if instID == "" {
			instID = CanonicalInstrumentID(tick.ExchangeID, tick.Symbol)
		}
		if instID == "" || tick.PriceMinor <= 0 {
			return nil
		}
		now := tick.LogicalTime
		if now.IsZero() {
			now = env.EventTimestamp
		}
		_, err := c.mgr.Dispatch(ctx, matching.Command{
			CommandID:      "mkt-tick-" + env.EventID,
			Type:           matching.CmdPriceTick,
			InstrumentID:   instID,
			ExchangeID:     tick.ExchangeID,
			Symbol:         tick.Symbol,
			Currency:       tick.Currency,
			LastPriceMinor: tick.PriceMinor,
			CorrelationID:  env.CorrelationID,
			Now:            now,
		})
		return err

	case "market.orderbook.updated":
		var bk marketBookPayload
		if err := json.Unmarshal(env.Payload, &bk); err != nil {
			c.log.Warn("ignoring invalid market.orderbook.updated payload", "event_id", env.EventID, "error", err)
			return nil
		}
		instID := CanonicalInstrumentID(bk.ExchangeID, bk.Symbol)
		if instID == "" {
			return nil
		}
		bids := make([]orderbook.SyntheticLevel, 0, len(bk.Bids))
		for _, b := range bk.Bids {
			bids = append(bids, orderbook.SyntheticLevel{PriceMinor: b.PriceMinor, Quantity: b.Quantity})
		}
		asks := make([]orderbook.SyntheticLevel, 0, len(bk.Asks))
		for _, a := range bk.Asks {
			asks = append(asks, orderbook.SyntheticLevel{PriceMinor: a.PriceMinor, Quantity: a.Quantity})
		}
		_, err := c.mgr.Dispatch(ctx, matching.Command{
			CommandID:     "mkt-book-" + env.EventID,
			Type:          matching.CmdSyntheticBook,
			InstrumentID:  instID,
			ExchangeID:    bk.ExchangeID,
			Symbol:        bk.Symbol,
			Currency:      bk.Currency,
			SynBids:       bids,
			SynAsks:       asks,
			CorrelationID: env.CorrelationID,
			Now:           bk.SimulationTime,
		})
		return err
	}
	return nil
}
