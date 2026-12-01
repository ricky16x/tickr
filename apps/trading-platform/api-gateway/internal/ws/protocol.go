// Package ws implements the /ws/v1/market WebSocket gateway with bounded client queues,
// subscription management, heartbeats, and slow-client backpressure isolation.
package ws

import (
	"fmt"
	"strings"
	"time"
)

const ProtocolVersion = 1

// Supported subscription channels on /ws/v1/market.
const (
	ChannelQuotes    = "quotes"
	ChannelOrderBook = "orderbook"
	ChannelCandles   = "candles"
	ChannelActivity  = "activity"
	ChannelStatus    = "status"
	ChannelAccount   = "account"
)

// ClientCommand represents an inbound WebSocket control message from a client.
type ClientCommand struct {
	Action      string   `json:"action"` // subscribe | unsubscribe | ping
	Channels    []string `json:"channels"`
	Instruments []string `json:"instruments"`
}

// Event represents the versioned outbound WebSocket message format.
type Event struct {
	Type         string    `json:"type"`
	Version      int       `json:"version"`
	EventID      string    `json:"event_id,omitempty"`
	InstrumentID string    `json:"instrument_id,omitempty"`
	Sequence     int64     `json:"sequence,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	Data         any       `json:"data,omitempty"`
}

// ValidateCommand checks action and channel names on a ClientCommand.
func ValidateCommand(cmd ClientCommand) error {
	action := strings.ToLower(strings.TrimSpace(cmd.Action))
	switch action {
	case "ping":
		return nil
	case "subscribe", "unsubscribe":
		if len(cmd.Channels) == 0 {
			return fmt.Errorf("at least one channel is required")
		}
		for _, ch := range cmd.Channels {
			if !IsValidChannel(ch) {
				return fmt.Errorf("unsupported channel %q", ch)
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported action %q", cmd.Action)
	}
}

// IsValidChannel reports whether ch is a supported /ws/v1/market subscription channel.
func IsValidChannel(ch string) bool {
	switch strings.ToLower(strings.TrimSpace(ch)) {
	case ChannelQuotes, ChannelOrderBook, ChannelCandles, ChannelActivity, ChannelStatus, ChannelAccount:
		return true
	default:
		return false
	}
}

// IsProtectedChannel reports whether subscribing to ch requires an authenticated WebSocket session.
func IsProtectedChannel(ch string) bool {
	return strings.EqualFold(strings.TrimSpace(ch), ChannelAccount)
}

func channelForEventType(eventType string) string {
	switch eventType {
	case "quote.updated":
		return ChannelQuotes
	case "orderbook.updated":
		return ChannelOrderBook
	case "candle.updated":
		return ChannelCandles
	case "market.scenario.changed", "market.session.changed":
		return ChannelStatus
	default:
		return ChannelActivity
	}
}
