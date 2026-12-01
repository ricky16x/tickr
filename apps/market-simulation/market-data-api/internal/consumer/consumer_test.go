package consumer

import (
	"context"
	"io"
	"testing"
	"time"

	"tickr/apps/market-simulation/market-data-api/internal/aggregator"
	"tickr/apps/market-simulation/market-data-api/internal/stream"
	"tickr/pkg/events"
	"tickr/pkg/logger"
)

func TestProcessorUpdatesAggregatorsAndBroadcaster(t *testing.T) {
	qa := aggregator.NewQuoteAggregator(10 * time.Second)
	ca := aggregator.NewCandleAggregator()
	bm := aggregator.NewOrderBookManager()
	bc := stream.NewBroadcaster(16)

	ch, unsub := bc.Subscribe([]string{"NSE-SIM:RELIANCE"})
	defer unsub()

	proc := NewProcessor(qa, ca, bm, nil, bc, nil, nil, logger.New("consumer-test", "info", io.Discard), Config{})

	env, err := events.NewEnvelope(
		"market.price.ticks", "v1", "NSE-SIM:RELIANCE", "corr-1", "", "market-engine",
		tickPayload{
			InstrumentID: "NSE-SIM:RELIANCE",
			ExchangeID:   "NSE-SIM",
			Symbol:       "RELIANCE",
			Currency:     "INR",
			TickSequence: 42,
			LogicalTime:  time.Now().UTC(),
			PriceMinor:   295500,
			BidMinor:     295450,
			AskMinor:     295550,
			Volume:       300,
			Scenario:     "NORMAL",
		},
	)
	if err != nil {
		t.Fatalf("NewEnvelope: %v", err)
	}

	if err := proc.HandleMessage(context.Background(), "market.price.ticks", "NSE-SIM:RELIANCE", env); err != nil {
		t.Fatalf("HandleMessage: %v", err)
	}
	// Duplicate call should be ignored without emitting duplicate stream event
	if err := proc.HandleMessage(context.Background(), "market.price.ticks", "NSE-SIM:RELIANCE", env); err != nil {
		t.Fatalf("duplicate HandleMessage: %v", err)
	}

	select {
	case msg := <-ch:
		if msg.GetEventType() != "quote.updated" || msg.GetSequence() != 42 {
			t.Fatalf("unexpected streamed message: %+v", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("expected streamed quote.updated message")
	}

	select {
	case extra := <-ch:
		t.Fatalf("did not expect duplicate broadcast, got %+v", extra)
	case <-time.After(50 * time.Millisecond):
	}
}
