package config

import (
	"fmt"
	"strings"
)

// MinProductionSecretLen is the minimum length accepted for signing keys and API keys outside development.
const MinProductionSecretLen = 32

// weakSecretMarkers identify the sample credentials shipped in .env.example and in service fallbacks.
var weakSecretMarkers = []string{
	"change-in-production", "tickr_local_", "tickr_dev_", "tickr-dev-", "changeme", "password", "default",
}

// IsProduction reports whether environment names a non-development deployment.
// It fails closed so any value outside the explicit development allowlist is treated as production-like.
func IsProduction(environment string) bool {
	switch strings.ToLower(strings.TrimSpace(environment)) {
	case "", "development", "dev", "local", "test":
		return false
	default:
		return true
	}
}

// CheckSecret rejects weak or sample secrets when the service runs in a production-like environment.
// In development it always succeeds so local stacks keep working with .env.example values.
func CheckSecret(environment, name, value string) error {
	if !IsProduction(environment) {
		return nil
	}
	v := strings.TrimSpace(value)
	if len(v) < MinProductionSecretLen {
		return fmt.Errorf("%s must be at least %d characters when TICKR_ENV=%s", name, MinProductionSecretLen, environment)
	}
	lower := strings.ToLower(v)
	for _, marker := range weakSecretMarkers {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("%s looks like a sample/development secret (contains %q); set a unique value when TICKR_ENV=%s", name, marker, environment)
		}
	}
	return nil
}
