package auth_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"tickr/apps/trading-platform/user-service/internal/auth"
)

func TestArgon2PasswordHashingAndPolicy(t *testing.T) {
	if err := auth.ValidatePasswordPolicy("short"); err == nil {
		t.Fatal("expected short password rejection")
	}

	hash, err := auth.HashPassword("StrongPass!2026")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("unexpected PHC hash format: %s", hash)
	}

	ok, err := auth.VerifyPassword("StrongPass!2026", hash)
	if err != nil || !ok {
		t.Fatalf("expected valid password match, ok=%v err=%v", ok, err)
	}

	badOK, err := auth.VerifyPassword("WrongPass!2026", hash)
	if err != nil || badOK {
		t.Fatalf("expected wrong password mismatch, ok=%v err=%v", badOK, err)
	}

	auth.VerifyDummyPassword("WrongPass!2026")
}

func TestRefreshTokenAndRateLimiter(t *testing.T) {
	raw, digest, err := auth.GenerateRefreshToken()
	if err != nil || raw == "" || len(digest) != 64 {
		t.Fatalf("GenerateRefreshToken failed: raw=%q len(digest)=%d err=%v", raw, len(digest), err)
	}
	if auth.HashRefreshToken(raw) != digest {
		t.Fatal("HashRefreshToken mismatch")
	}

	rl := auth.NewRateLimiter(nil)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if !rl.Allow(ctx, "login:ip:127.0.0.1", 3, time.Minute) {
			t.Fatalf("request %d unexpectedly rate-limited", i+1)
		}
	}
	if rl.Allow(ctx, "login:ip:127.0.0.1", 3, time.Minute) {
		t.Fatal("expected 4th request to be rate-limited")
	}
}
