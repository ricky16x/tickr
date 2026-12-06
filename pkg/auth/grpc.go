package auth

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const (
	// InternalTokenHeader carries the shared service-to-service authentication token over gRPC metadata.
	InternalTokenHeader = "x-service-token"
	// VerifiedUserHeader carries the authenticated end-user ID across trusted internal gRPC hops.
	VerifiedUserHeader = "x-verified-user-id"

	devFallbackInternalToken = "tickr-dev-internal-grpc-token-change-in-production"
)

// InternalGRPCTokenFromEnv returns the configured INTERNAL_GRPC_TOKEN, failing closed for any
// environment outside the explicit development/local/test allowlist (including empty env).
func InternalGRPCTokenFromEnv(environment string) (string, error) {
	tok := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TOKEN"))
	env := strings.ToLower(strings.TrimSpace(environment))
	if tok == "" {
		switch env {
		case "development", "dev", "local", "test":
			return devFallbackInternalToken, nil
		default:
			return "", fmt.Errorf("INTERNAL_GRPC_TOKEN must be set when TICKR_ENV is %q", environment)
		}
	}
	if len(tok) < 16 {
		return "", fmt.Errorf("INTERNAL_GRPC_TOKEN must be at least 16 characters")
	}
	return tok, nil
}

func validateInternalToken(ctx context.Context, expected []byte) error {
	if len(expected) == 0 {
		return status.Error(codes.Unauthenticated, "internal service token verifier unconfigured")
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing internal gRPC metadata")
	}
	vals := md.Get(InternalTokenHeader)
	if len(vals) == 0 || subtle.ConstantTimeCompare([]byte(vals[0]), expected) != 1 {
		return status.Error(codes.Unauthenticated, "invalid internal service token")
	}
	return nil
}

// NewInternalUnaryServerInterceptor enforces shared-secret metadata authentication on unary RPCs.
func NewInternalUnaryServerInterceptor(expectedToken string) grpc.UnaryServerInterceptor {
	expected := []byte(expectedToken)
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if err := validateInternalToken(ctx, expected); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// NewInternalStreamServerInterceptor enforces shared-secret metadata authentication on streaming RPCs.
func NewInternalStreamServerInterceptor(expectedToken string) grpc.StreamServerInterceptor {
	expected := []byte(expectedToken)
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if err := validateInternalToken(ss.Context(), expected); err != nil {
			return err
		}
		return handler(srv, ss)
	}
}

// NewInternalUnaryClientInterceptor attaches the internal service token on outgoing unary RPCs.
func NewInternalUnaryClientInterceptor(token string) grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		if token != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, InternalTokenHeader, token)
		}
		return invoker(ctx, method, req, reply, cc, opts...)
	}
}

// NewInternalStreamClientInterceptor attaches the internal service token on outgoing streaming RPCs.
func NewInternalStreamClientInterceptor(token string) grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		if token != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, InternalTokenHeader, token)
		}
		return streamer(ctx, desc, cc, method, opts...)
	}
}

// InternalServerOptions returns gRPC server options enabling internal token verification
// on both unary and streaming RPCs and optional TLS/mTLS.
func InternalServerOptions(environment string) ([]grpc.ServerOption, error) {
	tok, err := InternalGRPCTokenFromEnv(environment)
	if err != nil {
		return nil, err
	}
	opts := []grpc.ServerOption{
		grpc.UnaryInterceptor(NewInternalUnaryServerInterceptor(tok)),
		grpc.StreamInterceptor(NewInternalStreamServerInterceptor(tok)),
	}
	certPath := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TLS_CERT"))
	keyPath := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TLS_KEY"))
	caPath := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TLS_CA"))
	if certPath != "" && keyPath != "" {
		cert, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return nil, fmt.Errorf("load internal gRPC TLS keypair: %w", err)
		}
		tlsCfg := &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
		if caPath != "" {
			caPEM, err := os.ReadFile(caPath)
			if err != nil {
				return nil, fmt.Errorf("read internal gRPC CA: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(caPEM) {
				return nil, fmt.Errorf("invalid internal gRPC CA PEM")
			}
			tlsCfg.ClientCAs = pool
			tlsCfg.ClientAuth = tls.RequireAndVerifyClientCert
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(tlsCfg)))
	}
	return opts, nil
}

// InternalClientOptions returns gRPC dial options attaching internal service auth and optional TLS/mTLS.
func InternalClientOptions(environment string) ([]grpc.DialOption, error) {
	tok, err := InternalGRPCTokenFromEnv(environment)
	if err != nil {
		return nil, err
	}
	credsOpt := grpc.WithTransportCredentials(insecure.NewCredentials())
	caPath := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TLS_CA"))
	certPath := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TLS_CERT"))
	keyPath := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TLS_KEY"))
	if caPath != "" {
		caPEM, err := os.ReadFile(caPath)
		if err != nil {
			return nil, fmt.Errorf("read internal gRPC CA: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(caPEM) {
			return nil, fmt.Errorf("invalid internal gRPC CA PEM")
		}
		tlsCfg := &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}
		if certPath != "" && keyPath != "" {
			cert, err := tls.LoadX509KeyPair(certPath, keyPath)
			if err != nil {
				return nil, fmt.Errorf("load internal gRPC client TLS keypair: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
		credsOpt = grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg))
	}
	return []grpc.DialOption{
		credsOpt,
		grpc.WithUnaryInterceptor(NewInternalUnaryClientInterceptor(tok)),
		grpc.WithStreamInterceptor(NewInternalStreamClientInterceptor(tok)),
	}, nil
}

// WithVerifiedUserMetadata attaches the verified user identity to outgoing gRPC metadata.
func WithVerifiedUserMetadata(ctx context.Context, userID string) context.Context {
	if strings.TrimSpace(userID) == "" {
		return ctx
	}
	return metadata.AppendToOutgoingContext(ctx, VerifiedUserHeader, strings.TrimSpace(userID))
}

// VerifiedUserFromIncomingContext returns the x-verified-user-id metadata value if present.
func VerifiedUserFromIncomingContext(ctx context.Context) string {
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	vals := md.Get(VerifiedUserHeader)
	if len(vals) == 0 {
		return ""
	}
	return strings.TrimSpace(vals[0])
}
