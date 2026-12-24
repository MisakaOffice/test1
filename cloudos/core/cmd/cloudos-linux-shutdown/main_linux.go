package main

import (
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/linuxroot"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "prepare":
		err = linuxroot.PrepareShutdown()
	case len(os.Args) >= 2:
		err = linuxroot.Shutdown(os.Args[1])
	default:
		err = fmt.Errorf("expected prepare or systemd shutdown verb")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "CLOUDOS_SHUTDOWN_REFUSED:", err)
		os.Exit(1)
	}
}
