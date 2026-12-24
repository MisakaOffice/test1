package main

import (
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/fastboot"
)

func fixture(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.LimitReader(file, limit+1))
}

func run(args []string) error {
	if len(args) == 3 && args[0] == "result" {
		ticket, err := hex.DecodeString(args[2])
		if err != nil {
			return err
		}
		return fastboot.RecordProbeResult(args[1], ticket)
	}
	if len(args) != 5 {
		return fmt.Errorf("usage: fastboot-probe NEW_LEDGER_DIR POOL_ID INSTANCE_ID ESP_GUID_LE_HEX OFFLINE_INSTANCE_DIR")
	}
	input := fastboot.ProbeInput{PoolID: args[1], InstanceID: args[2], ESP: args[3]}
	var err error
	input.BCD, err = fixture(filepath.Join(args[4], "BCD"), 1<<20)
	if err != nil {
		return err
	}
	input.Manager, err = fixture(filepath.Join(args[4], "bootmgfw.efi"), 16<<20)
	if err != nil {
		return err
	}
	if err := os.Mkdir(args[0], 0700); err != nil {
		return err
	}
	permit, err := fastboot.PrepareProbe(args[0], input)
	if err != nil {
		return err
	}
	_, err = fmt.Println(hex.EncodeToString(permit))
	return err
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
