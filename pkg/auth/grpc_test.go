package auth

import (
	"context"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestInternalUnaryServerInterceptor(t *testing.T) {
	interceptor := NewInternalUnaryServerInterceptor("super-secret-internal-token-2026")
	called := false
	handler := func(ctx context.Context, req any) (any, error) {
		called = true
		return "ok", nil
	}

	// Missing metadata -> Unauthenticated
	_, err := interceptor(context.Background(), nil, &grpc.UnaryServerInfo{}, handler)
	if status.Code(err) != codes.Unauthenticated || called {
		t.Fatalf("expected Unauthenticated for missing token, got err=%v called=%v", err, called)
	}

	// Wrong token -> Unauthenticated
	wrongCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(InternalTokenHeader, "wrong-token"))
	_, err = interceptor(wrongCtx, nil, &grpc.UnaryServerInfo{}, handler)
	if status.Code(err) != codes.Unauthenticated || called {
		t.Fatalf("expected Unauthenticated for wrong token, got err=%v called=%v", err, called)
	}

	// Valid token -> passes through
	okCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(InternalTokenHeader, "super-secret-internal-token-2026"))
	resp, err := interceptor(okCtx, nil, &grpc.UnaryServerInfo{}, handler)
	if err != nil || !called || resp != "ok" {
		t.Fatalf("expected handler success, got resp=%v err=%v called=%v", resp, err, called)
	}
}

func TestInternalGRPCTokenFromEnv(t *testing.T) {
	t.Setenv("INTERNAL_GRPC_TOKEN", "")
	if tok, err := InternalGRPCTokenFromEnv("development"); err != nil || tok == "" {
		t.Fatalf("expected dev fallback token, got %q err=%v", tok, err)
	}
	if _, err := InternalGRPCTokenFromEnv("production"); err == nil {
		t.Fatal("expected error in production when INTERNAL_GRPC_TOKEN is unset")
	}
}
