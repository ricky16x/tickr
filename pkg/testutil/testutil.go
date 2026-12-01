// Package testutil provides shared helpers for unit and live Docker integration tests.
package testutil

import (
	"os"
	"strings"
	"testing"
)

// RequireIntegration skips the test unless TICKR_INTEGRATION_TESTS=1 is set.
func RequireIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("TICKR_INTEGRATION_TESTS") != "1" {
		t.Skip("skipping integration test; set TICKR_INTEGRATION_TESTS=1 to enable")
	}
}

// EnvOrDefault reads an environment variable or falls back to def.
func EnvOrDefault(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}
