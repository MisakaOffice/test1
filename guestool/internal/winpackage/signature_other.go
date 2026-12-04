//go:build !windows

package winpackage

import "context"

func verifySignature(context.Context, packageFiles) error {
	return errSignatureUnavailable
}
