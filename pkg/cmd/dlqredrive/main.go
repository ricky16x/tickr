// Command dlqredrive moves messages from a TICKR RabbitMQ dead-letter queue (<queue>.dlq)
// back onto the tickr.tasks exchange so the consumer retries them.
//
//	go run ./cmd/dlqredrive -queue notifications.email -max 100
//	go run ./cmd/dlqredrive -all
//
// Each message is re-published with publisher confirms before it is acknowledged on the DLQ,
// so a crash mid-run never loses a message (it may be delivered twice; consumers are idempotent
// through processed_events).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"tickr/pkg/rabbitmq"
)

// Work queues declared by scripts/init-rabbitmq.sh; each has a "<name>.dlq" dead-letter queue.
var knownQueues = []string{
	"notifications.email", "notifications.push", "reports.generate",
	"portfolio.snapshots", "analytics.backfill", "system.reconciliation",
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("dlqredrive", flag.ContinueOnError)
	url := fs.String("url", os.Getenv("RABBITMQ_URL"), "AMQP URL (default $RABBITMQ_URL)")
	queue := fs.String("queue", "", "work queue whose <queue>.dlq should be redriven")
	all := fs.Bool("all", false, "redrive every known TICKR dead-letter queue")
	exchange := fs.String("exchange", "tickr.tasks", "target exchange")
	max := fs.Int("max", 100, "maximum messages to move per queue")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	queues, err := selectQueues(*queue, *all)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 2
	}
	if *url == "" {
		fmt.Fprintln(os.Stderr, "error: -url or RABBITMQ_URL is required")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	exit := 0
	for _, q := range queues {
		moved, err := rabbitmq.RedriveQueue(ctx, rabbitmq.Config{URL: *url}, DLQName(q), *exchange, q, *max)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: moved %d then failed: %v\n", DLQName(q), moved, err)
			exit = 1
			continue
		}
		fmt.Printf("%s: redriven %d message(s) to %s/%s\n", DLQName(q), moved, *exchange, q)
	}
	return exit
}

// DLQName returns the dead-letter queue name for a work queue.
func DLQName(queue string) string { return queue + ".dlq" }

func selectQueues(queue string, all bool) ([]string, error) {
	switch {
	case all && queue != "":
		return nil, fmt.Errorf("use either -queue or -all, not both")
	case all:
		return append([]string(nil), knownQueues...), nil
	case queue == "":
		return nil, fmt.Errorf("one of -queue or -all is required")
	}
	for _, k := range knownQueues {
		if k == queue {
			return []string{queue}, nil
		}
	}
	return nil, fmt.Errorf("unknown queue %q (known: %v)", queue, knownQueues)
}
