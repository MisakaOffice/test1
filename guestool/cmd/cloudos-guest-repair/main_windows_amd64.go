package main

import (
	"fmt"
	"os"

	"clouddesktop/guestool/internal/guestrepair"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "cloudos-guest-repair takes no arguments and runs only under the Windows Service Control Manager")
		os.Exit(2)
	}
	if err := guestrepair.RunService(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
