package outbox

import (
	"testing"
	"time"
)

func TestNewRelayRejectsInvalidTables(t *testing.T) {
	if _, err := NewRelay(nil, Config{Table: "ledger_outbox"}); err == nil {
		t.Fatal("expected error for nil pool")
	}
	for _, table := range []string{"users", "ledger_outbox; DROP TABLE users", ""} {
		if allowedTables[table] {
			t.Fatalf("unexpectedly allowed table %q", table)
		}
	}
	for _, table := range []string{"ledger_outbox", "order_outbox", "matching_outbox", "portfolio_outbox"} {
		if !allowedTables[table] {
			t.Fatalf("expected table %q in allowlist", table)
		}
	}
}

func TestBackoffDurationBounds(t *testing.T) {
	if got := BackoffDuration(0, time.Second, 30*time.Second); got != time.Second {
		t.Fatalf("expected 1s at retry 0, got %v", got)
	}
	if got := BackoffDuration(3, time.Second, 30*time.Second); got != 8*time.Second {
		t.Fatalf("expected 8s at retry 3, got %v", got)
	}
	if got := BackoffDuration(10, time.Second, 30*time.Second); got != 30*time.Second {
		t.Fatalf("expected capped 30s at retry 10, got %v", got)
	}
}
