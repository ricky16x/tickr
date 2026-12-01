// Package domain maps trading and risk domain events into typed email/push notifications.
package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"tickr/pkg/events"
)

const (
	ChannelEmail = "EMAIL"
	ChannelPush  = "PUSH"

	StatusQueued       = "QUEUED"
	StatusSent         = "SENT"
	StatusFailed       = "FAILED"
	StatusDeadLettered = "DEAD_LETTERED"
)

// Notification represents a durable user notification across EMAIL/PUSH channels.
type Notification struct {
	ID             string          `json:"id"`
	UserID         string          `json:"user_id"`
	EventID        string          `json:"event_id"`
	EventType      string          `json:"event_type"`
	Channel        string          `json:"channel"`
	Title          string          `json:"title"`
	Body           string          `json:"body"`
	Severity       string          `json:"severity"`
	Payload        json.RawMessage `json:"payload"`
	DeliveryStatus string          `json:"delivery_status"`
	Attempts       int             `json:"attempts"`
	LastError      string          `json:"last_error,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	SentAt         *time.Time      `json:"sent_at,omitempty"`
}

// BuildFromDomainEvent extracts user-scoped notifications from Kafka domain envelopes.
// Returns nil slice cleanly for system/non-user-targeted events.
func BuildFromDomainEvent(topic string, env events.Envelope) ([]Notification, error) {
	var rawMap map[string]any
	if err := json.Unmarshal(env.Payload, &rawMap); err != nil {
		return nil, fmt.Errorf("decode notification source payload: %w", err)
	}
	userID := strings.TrimSpace(strField(rawMap, "user_id"))
	if userID == "" {
		return nil, nil
	}

	title := ""
	body := ""
	severity := "INFO"
	channels := []string{ChannelPush}

	switch topic {
	case "trading.orders.accepted":
		sym := strField(rawMap, "instrument_id")
		side := strField(rawMap, "side")
		qty := intField(rawMap, "quantity")
		title = fmt.Sprintf("Order Accepted: %s %s", side, sym)
		body = fmt.Sprintf("Order %s accepted (%s %d %s).", strField(rawMap, "order_id"), side, qty, sym)
		channels = []string{ChannelPush, ChannelEmail}

	case "trading.orders.updated":
		status := strings.ToUpper(strField(rawMap, "status"))
		sym := strField(rawMap, "instrument_id")
		filled := intField(rawMap, "filled_quantity")
		rem := intField(rawMap, "remaining_quantity")
		switch status {
		case "PARTIALLY_FILLED":
			title = fmt.Sprintf("Partial Fill: %s", sym)
			body = fmt.Sprintf("Order %s partially filled: %d filled, %d remaining.", strField(rawMap, "order_id"), filled, rem)
			severity = "SUCCESS"
		case "FILLED":
			title = fmt.Sprintf("Order Filled: %s", sym)
			body = fmt.Sprintf("Order %s completely filled (%d shares).", strField(rawMap, "order_id"), filled)
			severity = "SUCCESS"
			channels = []string{ChannelPush, ChannelEmail}
		case "REJECTED":
			title = fmt.Sprintf("Order Rejected: %s", sym)
			body = fmt.Sprintf("Order %s rejected: %s.", strField(rawMap, "order_id"), strField(rawMap, "reason"))
			severity = "WARNING"
			channels = []string{ChannelPush, ChannelEmail}
		default:
			return nil, nil
		}

	case "trading.orders.cancelled":
		status := strings.ToUpper(strField(rawMap, "status"))
		sym := strField(rawMap, "instrument_id")
		if status == "EXPIRED" {
			title = fmt.Sprintf("Order Expired: %s", sym)
			body = fmt.Sprintf("Order %s expired.", strField(rawMap, "order_id"))
		} else {
			title = fmt.Sprintf("Order Cancelled: %s", sym)
			body = fmt.Sprintf("Order %s cancelled.", strField(rawMap, "order_id"))
		}
		severity = "INFO"

	case "trading.risk.alerts":
		sev := strings.ToUpper(strField(rawMap, "severity"))
		if sev == "" {
			sev = "WARNING"
		}
		severity = sev
		title = "Risk & Account Alert"
		body = firstNonEmpty(strField(rawMap, "reason"), env.EventType)
		channels = []string{ChannelPush, ChannelEmail}

	case "trading.account.updated":
		txType := strField(rawMap, "transaction_type")
		if txType != "SETTLEMENT" && txType != "COMPENSATION" {
			return nil, nil
		}
		cur := strField(rawMap, "currency")
		title = fmt.Sprintf("Account %s Updated", cur)
		body = fmt.Sprintf("Available: %s %s, Reserved: %s %s (%s).", cur, strField(rawMap, "available"), cur, strField(rawMap, "reserved"), txType)
		channels = []string{ChannelPush}

	default:
		return nil, nil
	}

	out := make([]Notification, 0, len(channels))
	for _, ch := range channels {
		out = append(out, Notification{
			UserID:         userID,
			EventID:        env.EventID,
			EventType:      env.EventType,
			Channel:        ch,
			Title:          title,
			Body:           body,
			Severity:       severity,
			Payload:        env.Payload,
			DeliveryStatus: StatusQueued,
		})
	}
	return out, nil
}

func strField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func intField(m map[string]any, key string) int64 {
	v, ok := m[key]
	if !ok || v == nil {
		return 0
	}
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	default:
		return 0
	}
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
