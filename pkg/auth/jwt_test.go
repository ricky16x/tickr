package auth_test

import (
	"testing"
	"time"

	"tickr/pkg/auth"
)

func TestTokenManagerIssueAndVerify(t *testing.T) {
	tm, err := auth.NewTokenManager("tickr-test-jwt-secret-at-least-32-chars", 10*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}

	tok, exp, err := tm.IssueAccessToken("user-123", "trader@example.com", []string{"USER"})
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	if exp.Before(time.Now().UTC()) {
		t.Fatal("expected future expiry")
	}

	claims, err := tm.VerifyAccessToken(tok)
	if err != nil {
		t.Fatalf("VerifyAccessToken: %v", err)
	}
	if claims.UserID != "user-123" || claims.Email != "trader@example.com" || !auth.HasRole(claims.Roles, "USER") {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	if _, err := tm.VerifyAccessToken(tok + "tampered"); err == nil {
		t.Fatal("expected tampered token rejection")
	}

	otherTM, _ := auth.NewTokenManager("completely-different-secret-32chars!", 10*time.Minute)
	if _, err := otherTM.VerifyAccessToken(tok); err == nil {
		t.Fatal("expected wrong-secret rejection")
	}
}
