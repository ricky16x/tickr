// Package events defines the versioned TICKR domain event envelope matching shared/events/envelope.schema.json.
package events

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

var versionPattern = regexp.MustCompile(`^v[0-9]+$`)

// Envelope carries mandatory metadata for every Kafka and RabbitMQ domain event.
type Envelope struct {
	EventID        string          `json:"event_id"`
	EventType      string          `json:"event_type"`
	EventVersion   string          `json:"event_version"`
	AggregateID    string          `json:"aggregate_id"`
	EventTimestamp time.Time       `json:"event_timestamp"`
	CorrelationID  string          `json:"correlation_id"`
	CausationID    string          `json:"causation_id,omitempty"`
	ProducerID     string          `json:"producer_id"`
	Payload        json.RawMessage `json:"payload"`
}

// NewEnvelope builds and validates a versioned event envelope from any JSON-serializable payload.
func NewEnvelope(
	eventType string,
	eventVersion string,
	aggregateID string,
	correlationID string,
	causationID string,
	producerID string,
	payload any,
) (Envelope, error) {
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, fmt.Errorf("marshal event payload: %w", err)
	}
	if strings.TrimSpace(correlationID) == "" {
		correlationID = uuid.NewString()
	}

	env := Envelope{
		EventID:        uuid.NewString(),
		EventType:      eventType,
		EventVersion:   eventVersion,
		AggregateID:    aggregateID,
		EventTimestamp: time.Now().UTC(),
		CorrelationID:  correlationID,
		CausationID:    causationID,
		ProducerID:     producerID,
		Payload:        rawPayload,
	}
	if err := env.Validate(); err != nil {
		return Envelope{}, err
	}
	return env, nil
}

// Validate enforces all required fields from shared/events/envelope.schema.json.
func (e Envelope) Validate() error {
	if strings.TrimSpace(e.EventID) == "" {
		return fmt.Errorf("event_id is required")
	}
	if strings.TrimSpace(e.EventType) == "" {
		return fmt.Errorf("event_type is required")
	}
	if !versionPattern.MatchString(e.EventVersion) {
		return fmt.Errorf("event_version %q must match ^v[0-9]+$", e.EventVersion)
	}
	if strings.TrimSpace(e.AggregateID) == "" {
		return fmt.Errorf("aggregate_id is required")
	}
	if e.EventTimestamp.IsZero() {
		return fmt.Errorf("event_timestamp is required")
	}
	if strings.TrimSpace(e.CorrelationID) == "" {
		return fmt.Errorf("correlation_id is required")
	}
	if strings.TrimSpace(e.ProducerID) == "" {
		return fmt.Errorf("producer_id is required")
	}
	if len(e.Payload) == 0 || !json.Valid(e.Payload) {
		return fmt.Errorf("payload must be valid JSON")
	}
	return nil
}

// Marshal serializes a validated Envelope to JSON bytes.
func (e Envelope) Marshal() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(e)
}

// UnmarshalEnvelope decodes and validates a JSON-encoded Envelope.
func UnmarshalEnvelope(data []byte) (Envelope, error) {
	var env Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		return Envelope{}, fmt.Errorf("unmarshal envelope: %w", err)
	}
	if err := env.Validate(); err != nil {
		return Envelope{}, err
	}
	return env, nil
}
