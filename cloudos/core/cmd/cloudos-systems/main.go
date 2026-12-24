package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

const usage = "usage: cloudos-systems list | rename --id ID --name NAME | default --id ID | delete --id ID"

func main() {
	if runtime.GOOS != "linux" {
		fmt.Fprintln(os.Stderr, "cloudos-systems requires Linux")
		os.Exit(1)
	}
	if err := run(os.Args[1:], systemcatalog.Catalog{Dir: systemcatalog.DefaultDir}, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, catalog systemcatalog.Catalog, output io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	command := args[0]
	switch command {
	case "list":
		if len(args) != 1 {
			return errors.New(usage)
		}
	case "rename", "default", "delete":
		if len(args) < 3 {
			return errors.New(usage)
		}
		var id string
		var name string
		for index := 1; index < len(args); index += 2 {
			if index+1 == len(args) || args[index+1] == "" {
				return errors.New(usage)
			}
			switch args[index] {
			case "--id":
				if id != "" {
					return errors.New(usage)
				}
				id = args[index+1]
			case "--name":
				if command != "rename" || name != "" {
					return errors.New(usage)
				}
				name = args[index+1]
			default:
				return errors.New(usage)
			}
		}
		if id == "" || (command == "rename" && name == "") {
			return errors.New(usage)
		}
		var err error
		switch command {
		case "rename":
			err = catalog.Rename(id, name)
		case "default":
			err = catalog.SetDefault(id)
		case "delete":
			err = catalog.Delete(id)
		}
		if err != nil {
			return err
		}
	default:
		return errors.New(usage)
	}
	snapshot, err := catalog.List()
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(snapshot)
}
