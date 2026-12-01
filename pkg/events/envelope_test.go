package events

import (
	"testing"
)

func TestEnvelopeRoundTripAndValidation(t *testing.T) {
	env, err := NewEnvelope(
		"market.price.ticks",
		"v1",
		"NSE-SIM:RELIANCE",
		"corr-1",
		"cause-0",
		"market-engine",
		map[string]any{"price_minor": 295000},
	)
	if err != nil {
		t.Fatalf("unexpected error creating envelope: %v", err)
	}

	raw, err := env.Marshal()
	if err != nil {
		t.Fatalf("unexpected marshal error: %v", err)
	}

	decoded, err := UnmarshalEnvelope(raw)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}
	if decoded.EventID != env.EventID || decoded.AggregateID != "NSE-SIM:RELIANCE" {
		t.Fatalf("unexpected decoded envelope: %+v", decoded)
	}
}

func TestEnvelopeValidationRejectsInvalidVersion(t *testing.T) {
	_, err := NewEnvelope("market.price.ticks", "1.0", "US-SIM:AAPL", "c1", "", "market-engine", map[string]any{})
	if err == nil {
		t.Fatal("expected error for invalid event_version")
	}
}
