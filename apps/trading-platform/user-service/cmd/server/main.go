package main

import (
	"os"

	"github.com/tickr/tickr/pkg/health"
)

func main() {
	os.Exit(health.RunBootstrap("user-service"))
}
