package config_test

import (
	"strings"
	"testing"

	"tickr/pkg/config"
)

func TestCheckSecretDevelopmentAllowsSampleSecrets(t *testing.T) {
	for _, env := range []string{"", "development", "test", "local"} {
		if err := config.CheckSecret(env, "JWT_SECRET", "tickr-dev-jwt-secret-change-in-production-2026"); err != nil {
			t.Fatalf("env %q must accept sample secret, got %v", env, err)
		}
	}
}

func TestCheckSecretProductionRejectsWeakValues(t *testing.T) {
	cases := map[string]string{
		"too short":       "short-secret",
		"sample fallback": "tickr-dev-jwt-secret-change-in-production-2026",
		"env example key": "tickr_local_admin_jwt_secret_padded_to_32_chars",
		"contains marker": strings.Repeat("a", 40) + "password",
		"empty":           "",
		"whitespace only": strings.Repeat(" ", 40),
	}
	for name, v := range cases {
		for _, env := range []string{"production", "PROD", "staging"} {
			if err := config.CheckSecret(env, "JWT_SECRET", v); err == nil {
				t.Fatalf("%s/%s: expected rejection", name, env)
			}
		}
	}
}

func TestCheckSecretProductionAcceptsStrongSecret(t *testing.T) {
	if err := config.CheckSecret("production", "JWT_SECRET", "q8Zr2vN5xLm0TgHa7WcYb3PeUd9KjSf1Xo4Ri6Vt"); err != nil {
		t.Fatalf("strong secret rejected: %v", err)
	}
}
