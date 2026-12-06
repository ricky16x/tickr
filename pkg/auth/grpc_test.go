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

	// Empty verifier token must fail closed, never allow unauthenticated calls.
	emptyVerifier := NewInternalUnaryServerInterceptor("")
	if _, err := emptyVerifier(context.Background(), nil, &grpc.UnaryServerInfo{}, handler); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated when verifier token is empty, got err=%v", err)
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
	for _, devEnv := range []string{"development", "dev", "local", "test"} {
		if tok, err := InternalGRPCTokenFromEnv(devEnv); err != nil || tok == "" {
			t.Fatalf("expected dev fallback token for %q, got %q err=%v", devEnv, tok, err)
		}
	}
	for _, prodEnv := range []string{"", "production", "prod", "staging", "prd", "custom"} {
		if _, err := InternalGRPCTokenFromEnv(prodEnv); err == nil {
			t.Fatalf("expected fail-closed error for %q when INTERNAL_GRPC_TOKEN is unset", prodEnv)
		}
	}
}

type fakeServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (f *fakeServerStream) Context() context.Context { return f.ctx }

func TestInternalStreamServerInterceptor(t *testing.T) {
	interceptor := NewInternalStreamServerInterceptor("super-secret-internal-token-2026")
	called := false
	handler := func(_ any, _ grpc.ServerStream) error {
		called = true
		return nil
	}

	if err := interceptor(nil, &fakeServerStream{ctx: context.Background()}, &grpc.StreamServerInfo{}, handler); status.Code(err) != codes.Unauthenticated || called {
		t.Fatalf("expected Unauthenticated for streaming RPC missing token, got err=%v called=%v", err, called)
	}
	okCtx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(InternalTokenHeader, "super-secret-internal-token-2026"))
	if err := interceptor(nil, &fakeServerStream{ctx: okCtx}, &grpc.StreamServerInfo{}, handler); err != nil || !called {
		t.Fatalf("expected streaming handler success, got err=%v called=%v", err, called)
	}
}
