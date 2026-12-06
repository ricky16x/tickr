package errors

import (
	stderrors "errors"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestAppErrorMappings(t *testing.T) {
	cause := stderrors.New("db timeout")
	err := Wrap(CodeUnavailable, "postgres unreachable", cause)

	if !stderrors.Is(err, cause) {
		t.Fatal("expected wrapped cause to match errors.Is")
	}
	if err.HTTPStatus() != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", err.HTTPStatus())
	}
	if err.GRPCCode() != codes.Unavailable {
		t.Fatalf("expected codes.Unavailable, got %v", err.GRPCCode())
	}
	if got := HTTPStatusFromError(stderrors.New("plain")); got != http.StatusInternalServerError {
		t.Fatalf("expected 500 for non-AppError, got %d", got)
	}

	grpcErr := ToGRPCError(New(CodeForbidden, "admin required"))
	if st, ok := status.FromError(grpcErr); !ok || st.Code() != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied gRPC status, got %v", grpcErr)
	}

	rlErr := New(CodeRateLimited, "too many attempts")
	if rlErr.HTTPStatus() != http.StatusTooManyRequests || rlErr.GRPCCode() != codes.ResourceExhausted {
		t.Fatalf("unexpected rate limited mapping: http=%d grpc=%v", rlErr.HTTPStatus(), rlErr.GRPCCode())
	}

	rawErr := ToGRPCError(stderrors.New("pq: password authentication failed for user tickr"))
	if st, ok := status.FromError(rawErr); !ok || st.Code() != codes.Internal || st.Message() != "internal error" {
		t.Fatalf("expected sanitized internal gRPC error, got %v", rawErr)
	}
}
