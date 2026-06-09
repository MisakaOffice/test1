package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clouddesktop/guestool/internal/agent"
)

func main() {
	serverURL := flag.String("server", "http://127.0.0.1:8080", "TCI Server URL")
	count := flag.Int("count", 1, "number of simulated terminals")
	interval := flag.Duration("interval", 5*time.Second, "heartbeat and task polling interval")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log.Printf("starting guestool simulator server=%s count=%d interval=%s", *serverURL, *count, *interval)
	if err := agent.RunSimulator(ctx, agent.SimulatorConfig{
		ServerURL: *serverURL,
		Count:     *count,
		Interval:  *interval,
	}); err != nil {
		log.Fatal(err)
	}
}
