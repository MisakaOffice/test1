//go:build !linux

package imagegrant

import "errors"

func Issue(system, action string) error {
	return errors.New("administrative grants require installed CloudOS Linux")
}
func Consume(system, action string) error {
	return errors.New("administrative grants require installed CloudOS Linux")
}
