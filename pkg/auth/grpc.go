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

// InternalGRPCTokenFromEnv returns the configured INTERNAL_GRPC_TOKEN, requiring an explicit
// >=16-character secret in production/staging environments.
func InternalGRPCTokenFromEnv(environment string) (string, error) {
	tok := strings.TrimSpace(os.Getenv("INTERNAL_GRPC_TOKEN"))
	env := strings.ToLower(strings.TrimSpace(environment))
	if tok == "" {
		if env == "production" || env == "staging" || env == "prod" {
			return "", fmt.Errorf("INTERNAL_GRPC_TOKEN must be set in %s environment", environment)
		}
		return devFallbackInternalToken, nil
	}
	if len(tok) < 16 {
		return "", fmt.Errorf("INTERNAL_GRPC_TOKEN must be at least 16 characters")
	}
	return tok, nil
}

// NewInternalUnaryServerInterceptor enforces shared-secret metadata authentication when expectedToken is non-empty.
func NewInternalUnaryServerInterceptor(expectedToken string) grpc.UnaryServerInterceptor {
	expected := []byte(expectedToken)
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if len(expected) == 0 {
			return handler(ctx, req)
		}
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "missing internal gRPC metadata")
		}
		vals := md.Get(InternalTokenHeader)
		if len(vals) == 0 || subtle.ConstantTimeCompare([]byte(vals[0]), expected) != 1 {
			return nil, status.Error(codes.Unauthenticated, "invalid internal service token")
		}
		return handler(ctx, req)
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

// InternalServerOptions returns gRPC server options enabling internal token verification
// and optional TLS/mTLS when INTERNAL_GRPC_TLS_CERT and INTERNAL_GRPC_TLS_KEY are configured.
func InternalServerOptions(environment string) ([]grpc.ServerOption, error) {
	tok, err := InternalGRPCTokenFromEnv(environment)
	if err != nil {
		return nil, err
	}
	opts := []grpc.ServerOption{
		grpc.UnaryInterceptor(NewInternalUnaryServerInterceptor(tok)),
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
