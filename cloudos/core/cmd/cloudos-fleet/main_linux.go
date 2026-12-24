package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"clouddesktop/cloudos/core/internal/cloudfleet"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := cloudfleet.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
