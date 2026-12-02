package auth_test

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"tickr/pkg/auth"
)

const testSecret = "tickr-security-test-secret-0123456789"

func mustManager(t *testing.T) *auth.TokenManager {
	t.Helper()
	tm, err := auth.NewTokenManager(testSecret, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return tm
}

func claimsFor(typ, issuer string, exp time.Time) auth.TokenClaims {
	return auth.TokenClaims{
		UserID: "u1", Email: "a@b.co", Roles: []string{"USER"}, TokenType: typ,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject: "u1", Issuer: issuer, IssuedAt: jwt.NewNumericDate(time.Now().Add(-time.Minute)),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
	}
}

// Security regression: forged or malformed tokens must never verify.
func TestVerifyAccessTokenRejectsForgedTokens(t *testing.T) {
	tm := mustManager(t)
	future := time.Now().Add(time.Hour)

	sign := func(method jwt.SigningMethod, key any, c auth.TokenClaims) string {
		s, err := jwt.NewWithClaims(method, c).SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	cases := map[string]string{
		"alg none":        sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, claimsFor("access", "tickr-user-service", future)),
		"HS384 algorithm": sign(jwt.SigningMethodHS384, []byte(testSecret), claimsFor("access", "tickr-user-service", future)),
		"HS512 algorithm": sign(jwt.SigningMethodHS512, []byte(testSecret), claimsFor("access", "tickr-user-service", future)),
		"wrong issuer":    sign(jwt.SigningMethodHS256, []byte(testSecret), claimsFor("access", "evil-issuer", future)),
		"refresh typ":     sign(jwt.SigningMethodHS256, []byte(testSecret), claimsFor("refresh", "tickr-user-service", future)),
		"expired":         sign(jwt.SigningMethodHS256, []byte(testSecret), claimsFor("access", "tickr-user-service", time.Now().Add(-time.Minute))),
		"wrong key":       sign(jwt.SigningMethodHS256, []byte("another-secret-another-secret-12345"), claimsFor("access", "tickr-user-service", future)),
		"empty":           "",
		"garbage":         "not.a.jwt",
	}
	for name, tok := range cases {
		if _, err := tm.VerifyAccessToken(tok); err == nil {
			t.Errorf("%s: forged token was accepted", name)
		}
	}

	good := sign(jwt.SigningMethodHS256, []byte(testSecret), claimsFor("access", "tickr-user-service", future))
	if _, err := tm.VerifyAccessToken(good); err != nil {
		t.Fatalf("control token must verify: %v", err)
	}
}

func TestNewTokenManagerRejectsShortSecrets(t *testing.T) {
	if _, err := auth.NewTokenManager("short", time.Minute); err == nil {
		t.Fatal("expected short secret to be rejected")
	}
}
