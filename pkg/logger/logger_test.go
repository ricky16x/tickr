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
	ctx = WithCausationID(ctx, "cause-456")
	ctx = WithRequestID(ctx, "req-789")
	FromContext(ctx, log).Info("reserved funds", "amount_minor", 10500)

	var decoded map[string]any
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatalf("expected valid json log line, got error: %v", err)
	}
	if decoded["service"] != "ledger-service" {
		t.Fatalf("expected service=ledger-service, got %v", decoded["service"])
	}
	if decoded["correlation_id"] != "corr-123" || decoded["causation_id"] != "cause-456" || decoded["request_id"] != "req-789" {
		t.Fatalf("unexpected context fields: %+v", decoded)
	}
}
