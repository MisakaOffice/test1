package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func main() {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Second)
	defer cancel()
	returning := len(os.Args) == 2 && os.Args[1] == "return"
	err := factorynative.DirectLab(ctx, returning)
	fmt.Printf("DIRECT_LINUX return=%t elapsed=%s result=%v\n", returning, time.Since(started), err)
	action := "poweroff"
	if err == nil && !returning {
		action = "reboot"
	}
	if err := exec.Command("/usr/bin/systemctl", "--no-block", action).Run(); err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
