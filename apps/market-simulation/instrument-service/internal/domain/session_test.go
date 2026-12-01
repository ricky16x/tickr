package domain

import (
	"testing"
	"time"
)

func TestEvaluateSessionStateTimezones(t *testing.T) {
	nse := Exchange{
		ExchangeID:   "NSE-SIM",
		Timezone:     "Asia/Kolkata",
		SessionOpen:  "09:15:00",
		SessionClose: "15:30:00",
		Status:       "ACTIVE",
	}
	us := Exchange{
		ExchangeID:   "US-SIM",
		Timezone:     "America/New_York",
		SessionOpen:  "09:30:00",
		SessionClose: "16:00:00",
		Status:       "ACTIVE",
	}

	// 2026-12-01 (Tuesday) 04:00 UTC = 09:30 IST (NSE OPEN) & 23:00-1day EST (US CLOSED)
	t1 := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	if state, err := EvaluateSessionState(nse, t1); err != nil || state != "OPEN" {
		t.Fatalf("expected NSE-SIM OPEN at 09:30 IST, got %s (err=%v)", state, err)
	}
	if state, err := EvaluateSessionState(us, t1); err != nil || state != "CLOSED" {
		t.Fatalf("expected US-SIM CLOSED at 23:00 EST, got %s (err=%v)", state, err)
	}

	// 2026-12-01 14:30 UTC = 20:00 IST (NSE CLOSED) & 09:30 EST (US OPEN)
	t2 := time.Date(2026, 12, 1, 14, 30, 0, 0, time.UTC)
	if state, err := EvaluateSessionState(nse, t2); err != nil || state != "CLOSED" {
		t.Fatalf("expected NSE-SIM CLOSED at 20:00 IST, got %s (err=%v)", state, err)
	}
	if state, err := EvaluateSessionState(us, t2); err != nil || state != "OPEN" {
		t.Fatalf("expected US-SIM OPEN at 09:30 EST, got %s (err=%v)", state, err)
	}

	// Pre-open 09:05 IST (03:35 UTC)
	tPre := time.Date(2026, 12, 1, 3, 35, 0, 0, time.UTC)
	if state, err := EvaluateSessionState(nse, tPre); err != nil || state != "PRE_OPEN" {
		t.Fatalf("expected NSE-SIM PRE_OPEN at 09:05 IST, got %s (err=%v)", state, err)
	}

	// Weekend (Saturday 2026-12-05)
	tSat := time.Date(2026, 12, 5, 5, 0, 0, 0, time.UTC)
	if state, err := EvaluateSessionState(nse, tSat); err != nil || state != "CLOSED" {
		t.Fatalf("expected NSE-SIM CLOSED on Saturday, got %s (err=%v)", state, err)
	}
}
