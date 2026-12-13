package store_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/user-service/internal/auth"
	"tickr/apps/trading-platform/user-service/internal/store"
	"tickr/pkg/database"
	"tickr/pkg/testutil"
)

func TestPostgresUserAuthRefreshRotationAndConcurrency(t *testing.T) {
	testutil.RequireIntegration(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dsn := testutil.EnvOrDefault("USER_POSTGRES_DSN", "postgres://tickr:tickr_dev_password@localhost:5432/tickr_trading?sslmode=disable")
	pool, err := database.NewPostgresPool(ctx, database.PostgresConfig{DSN: dsn, MaxConns: 16, MinConns: 2})
	if err != nil {
		t.Fatalf("NewPostgresPool: %v", err)
	}
	defer pool.Close()

	st := store.NewPostgresUserStore(pool)
	email := "user-" + uuid.NewString() + "@tickr.dev"

	// 1. Concurrent duplicate registration with same normalized email must allow exactly one creation
	var created atomic.Int32
	var wg sync.WaitGroup
	for idx := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			e := email
			if idx%2 == 1 {
				e = " " + email + " "
			}
			_, regErr := st.RegisterUser(ctx, e, "Concurrent User", "StrongPass!2026")
			if regErr == nil {
				created.Add(1)
			}
		}(idx)
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Fatalf("expected exactly 1 successful registration on concurrent duplicates, got %d", created.Load())
	}

	// 2. Authenticate valid vs invalid credentials
	rec, err := st.AuthenticateUser(ctx, email, "StrongPass!2026")
	if err != nil {
		t.Fatalf("AuthenticateUser failed: %v", err)
	}
	if len(rec.TradingAccounts) != 2 {
		t.Fatalf("expected 2 trading accounts (INR & USD), got %+v", rec.TradingAccounts)
	}
	if _, err := st.AuthenticateUser(ctx, email, "WrongPassword!"); err == nil {
		t.Fatal("expected error for wrong password")
	}
	if _, err := st.AuthenticateUser(ctx, "missing-"+email, "StrongPass!2026"); err == nil {
		t.Fatal("expected error for unknown email")
	}

	// 3. Refresh token persistence, rotation, and reuse revocation
	raw1, hash1, err := auth.GenerateRefreshToken()
	if err != nil || raw1 == "" {
		t.Fatalf("GenerateRefreshToken: %v", err)
	}
	if err := st.StoreRefreshToken(ctx, rec.ID, hash1, time.Now().UTC().Add(time.Hour), "go-test", "127.0.0.1"); err != nil {
		t.Fatalf("StoreRefreshToken: %v", err)
	}

	_, hash2, _ := auth.GenerateRefreshToken()
	rotatedUser, err := st.RotateRefreshToken(ctx, hash1, hash2, time.Now().UTC().Add(time.Hour), "go-test", "127.0.0.1")
	if err != nil || rotatedUser.ID != rec.ID {
		t.Fatalf("RotateRefreshToken failed: %v", err)
	}

	// Within the grace window a concurrent tab may replay hash1 exactly once; a second replay fails.
	_, graceHash, _ := auth.GenerateRefreshToken()
	if _, err := st.RotateRefreshToken(ctx, hash1, graceHash, time.Now().UTC().Add(time.Hour), "go-test", "127.0.0.1"); err != nil {
		t.Fatalf("expected single grace-window replacement, got %v", err)
	}
	if _, err := st.RotateRefreshToken(ctx, hash1, "unused", time.Now().UTC().Add(time.Hour), "go-test", "127.0.0.1"); err == nil {
		t.Fatal("expected second replay to be rejected")
	}

	// Reusing hash1 after the grace window must fail and revoke active hash2
	if _, err := pool.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = revoked_at - INTERVAL '1 minute' WHERE token_hash = $1`, hash1); err != nil {
		t.Fatalf("age revoked token: %v", err)
	}
	if _, err := st.RotateRefreshToken(ctx, hash1, "unused", time.Now().UTC().Add(time.Hour), "go-test", "127.0.0.1"); err == nil {
		t.Fatal("expected revoked token reuse error")
	}
	_, hash3, _ := auth.GenerateRefreshToken()
	if _, err := st.RotateRefreshToken(ctx, hash2, hash3, time.Now().UTC().Add(time.Hour), "go-test", "127.0.0.1"); err == nil {
		t.Fatal("expected family revocation of hash2 after hash1 reuse")
	}
}
