package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/linuxboot"
)

func generate(input io.Reader, output io.Writer) error {
	var request struct {
		Manifest linuxboot.Manifest
		Pool     linuxboot.Pool
		Slot     string
		Mode     string
	}
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("expected one JSON request")
	}
	entry, err := linuxboot.MenuEntry(request.Manifest, request.Pool, request.Slot, request.Mode)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(entry)
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: cloudos-linux-menu <request.json")
		os.Exit(2)
	}
	if err := generate(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
