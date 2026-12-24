//go:build !windows

package main

import "errors"

func dispatchService(name, path string) error {
	return errors.New("Windows service mode requires Windows")
}
