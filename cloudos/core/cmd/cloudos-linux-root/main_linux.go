package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"clouddesktop/cloudos/core/internal/linuxroot"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := linuxroot.Mount(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "CLOUDOS_ROOT_REFUSED:", err)
		os.Exit(1)
	}
}
