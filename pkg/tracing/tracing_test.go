package tracing

import (
	"bytes"
	"context"
	"testing"
)

func TestInitNoopAndStdoutExporters(t *testing.T) {
	ctx := context.Background()

	shutdown, err := Init(ctx, Options{ServiceName: "test-svc", Enabled: false})
	if err != nil {
		t.Fatalf("unexpected error initializing noop tracer: %v", err)
	}
	if err := shutdown(ctx); err != nil {
		t.Fatalf("unexpected shutdown error: %v", err)
	}

	var buf bytes.Buffer
	shutdown, err = Init(ctx, Options{
		ServiceName: "test-svc",
		Environment: "test",
		Enabled:     true,
		Writer:      &buf,
	})
	if err != nil {
		t.Fatalf("unexpected error initializing stdout tracer: %v", err)
	}

	_, span := Tracer("pkg/tracing/test").Start(ctx, "sample-op")
	span.End()

	if err := shutdown(ctx); err != nil {
		t.Fatalf("unexpected shutdown error: %v", err)
	}
	if buf.Len() == 0 {
		t.Fatal("expected stdout trace span output on shutdown")
	}
}
