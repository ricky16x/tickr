package main

import "testing"

func TestSelectQueues(t *testing.T) {
	if q, err := selectQueues("notifications.email", false); err != nil || len(q) != 1 || DLQName(q[0]) != "notifications.email.dlq" {
		t.Fatalf("single queue: %v %v", q, err)
	}
	if q, err := selectQueues("", true); err != nil || len(q) != len(knownQueues) {
		t.Fatalf("all: %v %v", q, err)
	}
	for _, bad := range [][2]any{{"", false}, {"nope", false}, {"notifications.email", true}} {
		if _, err := selectQueues(bad[0].(string), bad[1].(bool)); err == nil {
			t.Fatalf("expected error for %v", bad)
		}
	}
}

func TestRunRejectsMissingURL(t *testing.T) {
	t.Setenv("RABBITMQ_URL", "")
	if code := run([]string{"-queue", "notifications.email"}); code != 2 {
		t.Fatalf("expected exit 2, got %d", code)
	}
}
