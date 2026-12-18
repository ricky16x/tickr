package transport

import (
	"context"
	"encoding/json"
	"log/slog"

	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
	"tickr/pkg/events"
)

// MarketTopics consumed by matching-engine to refresh synthetic liquidity and evaluate stop triggers.
// Each tick carries its own order book. market.orderbook.updated is deliberately not consumed: it is
// unordered relative to ticks, so it could overwrite a newer book or restore liquidity already filled.
var MarketTopics = []string{
	"market.price.ticks",
}

type marketTickPayload struct {
	InstrumentID string `json:"instrument_id"`
	ExchangeID   string `json:"exchange_id"`
	Symbol       string `json:"symbol"`
	Currency     string `json:"currency"`
	PriceMinor   int64  `json:"price_minor"`

	Book *marketBookPayload `json:"book"`
}

type marketBookLevel struct {
	PriceMinor int64 `json:"price_minor"`
	Quantity   int64 `json:"quantity"`
}

type marketBookPayload struct {
	Bids []marketBookLevel `json:"bids"`
	Asks []marketBookLevel `json:"asks"`
}

func syntheticLevels(levels []marketBookLevel) []orderbook.SyntheticLevel {
	out := make([]orderbook.SyntheticLevel, 0, len(levels))
	for _, l := range levels {
		out = append(out, orderbook.SyntheticLevel{PriceMinor: l.PriceMinor, Quantity: l.Quantity})
	}
	return out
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
		// Without its book a price could only trigger stops against stale quotes; the next tick supersedes it.
		if tick.Book == nil {
			c.log.Warn("ignoring market.price.ticks event without order book", "event_id", env.EventID, "instrument_id", instID)
			return nil
		}
		// Now is left zero so the actor stamps wall-clock time: order expires_at and submitted
		// trades use wall time, while the simulation clock can lag or lead it by days.
		_, err := c.mgr.Dispatch(ctx, matching.Command{
			CommandID:      "mkt-tick-" + env.EventID,
			Type:           matching.CmdPriceTick,
			InstrumentID:   instID,
			ExchangeID:     tick.ExchangeID,
			Symbol:         tick.Symbol,
			Currency:       tick.Currency,
			LastPriceMinor: tick.PriceMinor,
			HasBook:        true,
			SynBids:        syntheticLevels(tick.Book.Bids),
			SynAsks:        syntheticLevels(tick.Book.Asks),
			CorrelationID:  env.CorrelationID,
		})
		return err
	}
	return nil
}
