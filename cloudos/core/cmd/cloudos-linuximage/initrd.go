package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/linuximage"
)

func desktopInitrd(args []string) error {
	flags := flag.NewFlagSet("initrd", flag.ContinueOnError)
	source := flags.String("source", "", "original distribution initramfs")
	helper := flags.String("helper", "", "trusted Linux/amd64 CloudOS root helper")
	shutdown := flags.String("shutdown", "", "trusted Linux/amd64 CloudOS shutdown helper")
	output := flags.String("out", "", "new staging file (must not exist)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *source == "" || *helper == "" || *shutdown == "" || *output == "" {
		return errors.New("usage: cloudos-linuximage initrd --source INITRD --helper STATIC_HELPER --shutdown STATIC_EXIT_HELPER --out NEW_FILE")
	}
	original, err := os.Open(*source)
	if err != nil {
		return err
	}
	defer original.Close()
	input, err := os.Open(*helper)
	if err != nil {
		return err
	}
	defer input.Close()
	body, err := io.ReadAll(io.LimitReader(input, (32<<20)+1))
	if err != nil {
		return err
	}
	exitHelper, err := os.Open(*shutdown)
	if err != nil {
		return err
	}
	defer exitHelper.Close()
	exitBody, err := io.ReadAll(io.LimitReader(exitHelper, (32<<20)+1))
	if err != nil {
		return err
	}
	file, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = linuximage.WriteDesktopInitrd(file, original, body, exitBody)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("build staged initramfs: %w", errors.Join(err, os.Remove(*output)))
	}
	return nil
}
