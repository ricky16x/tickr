package logger

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestLoggerWritesStructuredJSON(t *testing.T) {
	var buf bytes.Buffer
	log := New("ledger-service", "debug", &buf)

	ctx := WithCorrelationID(context.Background(), "corr-123")
	FromContext(ctx, log).Info("reserved funds", "amount_minor", 10500)

	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("expected valid json log line, got error: %v", err)
	}
	if decoded["service"] != "ledger-service" {
		t.Fatalf("expected service=ledger-service, got %v", decoded["service"])
	}
	if decoded["correlation_id"] != "corr-123" {
		t.Fatalf("expected correlation_id=corr-123, got %v", decoded["correlation_id"])
	}
}
