package main

import (
	"fmt"
	"os"

	"clouddesktop/guestool/internal/datamount"
)

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "cloudos-datamount takes no arguments and runs only under the Windows Service Control Manager")
		os.Exit(2)
	}
	if err := datamount.RunService(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
