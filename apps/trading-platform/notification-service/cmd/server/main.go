package main

import (
	"os"

	"tickr/pkg/health"
)

func main() {
	os.Exit(health.RunBootstrap("notification-service"))
}
