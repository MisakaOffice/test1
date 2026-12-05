package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clouddesktop/guestool/internal/linuximage"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "poc" {
		return fmt.Errorf("usage: cloudos-linuximage poc --out NEW_DIR --qemu QEMU --firmware OVMF --kernel VMLINUZ --userspace FIXTURE_ROOT --modules MATCHING_MODULE_DIR")
	}
	var config linuximage.Config
	flags := flag.NewFlagSet("poc", flag.ContinueOnError)
	flags.StringVar(&config.Output, "out", "", "new directory for isolated fixture and QA evidence")
	flags.StringVar(&config.QEMU, "qemu", "qemu-system-x86_64", "QEMU system emulator")
	flags.StringVar(&config.Firmware, "firmware", "", "OVMF firmware code (read-only copy)")
	flags.StringVar(&config.Kernel, "kernel", "", "fixture Alpine virt EFI kernel")
	flags.StringVar(&config.Userspace, "userspace", "", "Alpine userspace with static BusyBox and e2fsprogs")
	flags.StringVar(&config.Modules, "modules", "", "modules built with the fixture kernel")
	flags.DurationVar(&config.Timeout, "boot-timeout", 45*time.Second, "per-boot timeout")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	result, err := linuximage.Run(ctx, config)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
