package sim

import (
	"fmt"
	"strings"
	"time"
)

// EvaluateSessionState evaluates PRE_OPEN, OPEN, HALTED, or CLOSED for an exchange
// at logicalTime in its configured IANA timezone.
func EvaluateSessionState(ex ExchangeSpec, logicalTime time.Time) (string, error) {
	if strings.EqualFold(ex.Status, "MAINTENANCE") || strings.EqualFold(ex.Status, "DISABLED") {
		return "HALTED", nil
	}

	loc, err := time.LoadLocation(ex.Timezone)
	if err != nil {
		return "", fmt.Errorf("load timezone %q: %w", ex.Timezone, err)
	}
	local := logicalTime.In(loc)

	switch local.Weekday() {
	case time.Saturday, time.Sunday:
		return "CLOSED", nil
	}

	openSec, err := parseHMS(ex.SessionOpen)
	if err != nil {
		return "", fmt.Errorf("parse session open %q: %w", ex.SessionOpen, err)
	}
	closeSec, err := parseHMS(ex.SessionClose)
	if err != nil {
		return "", fmt.Errorf("parse session close %q: %w", ex.SessionClose, err)
	}

	nowSec := local.Hour()*3600 + local.Minute()*60 + local.Second()
	preOpenStart := openSec - 15*60

	switch {
	case nowSec >= openSec && nowSec < closeSec:
		return "OPEN", nil
	case nowSec >= preOpenStart && nowSec < openSec:
		return "PRE_OPEN", nil
	default:
		return "CLOSED", nil
	}
}

func parseHMS(v string) (int, error) {
	t, err := time.Parse("15:04:05", strings.TrimSpace(v))
	if err != nil {
		t, err = time.Parse("15:04", strings.TrimSpace(v))
		if err != nil {
			return 0, err
		}
	}
	return t.Hour()*3600 + t.Minute()*60 + t.Second(), nil
}
