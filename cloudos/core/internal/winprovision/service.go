package winprovision

import (
	"clouddesktop/cloudos/core/internal/winpackage"
	"context"
)

func Service(ctx context.Context, request Request) (Result, error) {
	return provision(ctx, request, environment{
		guard: guardPE, run: systemTool,
		verify: func(ctx context.Context, root string) (qualification, error) {
			report, err := winpackage.Inspect(ctx, root)
			return qualification{verified: report.StructureValid && report.SignatureVerified && string(report.Status) == "signature_verified", status: string(report.Status)}, err
		},
	})
}
