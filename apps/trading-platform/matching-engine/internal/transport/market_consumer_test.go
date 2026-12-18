package transport_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
	"tickr/apps/trading-platform/matching-engine/internal/transport"
	"tickr/pkg/events"
)

const testInstrument = "NSE-SIM:INFY"

// recorder captures command results, which HandleMessage does not return.
type recorder struct {
	mu     sync.Mutex
	trades []matching.TradeRecord
}

func (r *recorder) PersistCommandResult(_ context.Context, _ matching.Command, res matching.CommandResult, _ *matching.EngineSnapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trades = append(r.trades, res.Trades...)
	return nil
}

func (r *recorder) all() []matching.TradeRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.trades)
}

func tickEnvelope(t *testing.T, id string, price, bid, ask int64, withBook bool) events.Envelope {
	t.Helper()
	payload := map[string]any{
		"instrument_id": testInstrument, "exchange_id": "NSE-SIM", "symbol": "INFY", "currency": "INR", "price_minor": price,
	}
	if withBook {
		payload["book"] = map[string]any{
			"bids": []map[string]any{{"price_minor": bid, "quantity": 1000}},
			"asks": []map[string]any{{"price_minor": ask, "quantity": 1000}},
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return events.Envelope{EventID: id, Payload: raw}
}

func TestStopOrdersFillAtTheBookOfTheTriggeringTick(t *testing.T) {
	for _, tc := range []struct {
		side                   string
		stop                   int64
		price, bid, ask, fills int64
	}{
		{orderbook.SideSell, 47500, 45600, 45590, 45610, 45590},
		{orderbook.SideBuy, 48500, 50400, 50390, 50410, 50410},
	} {
		t.Run(tc.side, func(t *testing.T) {
			ctx := context.Background()
			rec := &recorder{}
			mgr := actors.NewManager(ctx, actors.Config{QueueSize: 16, SnapshotInterval: 100, Persister: rec})
			defer mgr.Close()
			mc := transport.NewMarketConsumer(mgr, nil)
			send := func(env events.Envelope) {
				t.Helper()
				if err := mc.HandleMessage(ctx, "market.price.ticks", testInstrument, env); err != nil {
					t.Fatal(err)
				}
			}

			send(tickEnvelope(t, "t1", 48000, 48000, 48010, true))
			res, err := mgr.Dispatch(ctx, matching.Command{
				CommandID: "stop", Type: matching.CmdSubmit, InstrumentID: testInstrument, OrderID: "stop",
				UserID: "u1", AccountID: "a1", Side: tc.side, OrderType: orderbook.OrderTypeStopMarket,
				Quantity: 50, StopPriceMinor: tc.stop,
			})
			if err != nil || res.OrderStatus != matching.StatusOpen {
				t.Fatalf("stop should rest: %+v err=%v", res, err)
			}

			// A price without its book must not trigger the stop against the old quotes.
			send(tickEnvelope(t, "no-book", tc.price, 0, 0, false))
			if got := rec.all(); len(got) != 0 {
				t.Fatalf("bookless tick filled the stop: %+v", got)
			}

			send(tickEnvelope(t, "t2", tc.price, tc.bid, tc.ask, true))
			got := rec.all()
			if len(got) != 1 || got[0].PriceMinor != tc.fills || got[0].Quantity != 50 {
				t.Fatalf("want 50 shares at %d, got %s", tc.fills, fmt.Sprintf("%+v", got))
			}
		})
	}
}
