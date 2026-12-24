//go:build !linux && !windows

package runtime

import "errors"

func publishImportMediaDirectory(_, _ string) error { return errors.ErrUnsupported }
