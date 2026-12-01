// Package stream provides bounded non-blocking fan-out for real-time market data subscribers.
package stream

import (
	"sync"

	marketv1 "tickr/shared/gen/go/market/v1"
)

type subscriber struct {
	instruments map[string]struct{} // empty means subscribed to all
	ch          chan *marketv1.StreamQuotesResponse
}

// Broadcaster fans out real-time market events to gRPC StreamQuotes subscribers
// without letting any slow subscriber block market data processing.
type Broadcaster struct {
	mu      sync.RWMutex
	subs    map[uint64]*subscriber
	nextID  uint64
	bufSize int
}

// NewBroadcaster creates a Broadcaster with per-subscriber bounded channel capacity.
func NewBroadcaster(bufSize int) *Broadcaster {
	if bufSize <= 0 {
		bufSize = 128
	}
	return &Broadcaster{
		subs:    make(map[uint64]*subscriber),
		bufSize: bufSize,
	}
}

// Subscribe registers a subscriber channel filtered by optional instrument IDs/symbols.
func (b *Broadcaster) Subscribe(instruments []string) (<-chan *marketv1.StreamQuotesResponse, func()) {
	filter := make(map[string]struct{}, len(instruments))
	for _, id := range instruments {
		if id != "" {
			filter[id] = struct{}{}
		}
	}

	sub := &subscriber{
		instruments: filter,
		ch:          make(chan *marketv1.StreamQuotesResponse, b.bufSize),
	}

	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.subs[id] = sub
	b.mu.Unlock()

	unsubscribe := func() {
		b.mu.Lock()
		if existing, ok := b.subs[id]; ok {
			delete(b.subs, id)
			close(existing.ch)
		}
		b.mu.Unlock()
	}
	return sub.ch, unsubscribe
}

// Publish non-blockingly dispatches msg to matching subscribers (dropping on full buffer).
func (b *Broadcaster) Publish(msg *marketv1.StreamQuotesResponse) {
	if msg == nil {
		return
	}
	b.mu.RLock()
	defer b.mu.RUnlock()

	for _, sub := range b.subs {
		if len(sub.instruments) > 0 && msg.GetInstrumentId() != "" {
			_, matchID := sub.instruments[msg.GetInstrumentId()]
			symbol := ""
			if q := msg.GetQuote(); q != nil {
				symbol = q.GetSymbol()
			} else if ob := msg.GetOrderbook(); ob != nil {
				symbol = ob.GetSymbol()
			}
			_, matchSym := sub.instruments[symbol]
			if !matchID && !matchSym {
				continue
			}
		}
		select {
		case sub.ch <- msg:
		default:
			// Drop when subscriber buffer is saturated to isolate slow consumers.
		}
	}
}
