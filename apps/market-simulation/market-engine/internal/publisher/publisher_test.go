package publisher

import (
	"encoding/json"
	"testing"

	"tickr/apps/market-simulation/market-engine/internal/sim"
)

func TestPriceTickEventsCarryTheirOwnOrderBook(t *testing.T) {
	// Books are deliberately in a different order from ticks, as the simulator's workers can emit them.
	events := priceTickEvents(sim.TickBatch{
		Ticks: []sim.Tick{
			{InstrumentID: "NSE-SIM:INFY", ExchangeID: "NSE-SIM", Symbol: "INFY", PriceMinor: 45600},
			{InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", PriceMinor: 300000},
		},
		OrderBooks: []sim.OrderBook{
			{ExchangeID: "NSE-SIM", Symbol: "TCS", Bids: []sim.BookLevel{{PriceMinor: 299900, Quantity: 5}}},
			{ExchangeID: "NSE-SIM", Symbol: "INFY", Bids: []sim.BookLevel{{PriceMinor: 45590, Quantity: 7}}},
		},
	})
	want := []struct{ price, bid int64 }{{45600, 45590}, {300000, 299900}}
	if len(events) != len(want) {
		t.Fatalf("expected %d events, got %d", len(want), len(events))
	}
	for i, w := range want {
		raw, err := json.Marshal(events[i])
		if err != nil {
			t.Fatal(err)
		}
		// Field names are the wire contract read by the matching engine's market consumer.
		var got struct {
			InstrumentID string `json:"instrument_id"`
			PriceMinor   int64  `json:"price_minor"`
			Book         *struct {
				Bids []struct {
					PriceMinor int64 `json:"price_minor"`
					Quantity   int64 `json:"quantity"`
				} `json:"bids"`
			} `json:"book"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.PriceMinor != w.price || got.Book == nil || len(got.Book.Bids) != 1 || got.Book.Bids[0].PriceMinor != w.bid {
			t.Fatalf("event %d: want price %d with bid %d, got %s", i, w.price, w.bid, raw)
		}
	}
}
