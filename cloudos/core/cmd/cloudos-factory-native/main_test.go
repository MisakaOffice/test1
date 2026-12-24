package main

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func TestFactoryCLIBaselineVerbsStaySeparate(t *testing.T) {
	for _, verb := range []string{"baseline-status", "baseline-boot-status", "baseline-start", "baseline-update", "baseline-resume", "baseline-publish", "baseline-discard", "baseline-rollback", "baseline-init", "baseline-migrate", "baseline-migrate-rollback", "baseline-recover", "baseline-reclaim", "baseline-repair"} {
		t.Run(verb, func(t *testing.T) {
			var output, diagnostic bytes.Buffer
			code := runFactoryCLI(context.Background(), []string{verb}, &output, &diagnostic, func(context.Context, string) (factorynative.Result, error) {
				t.Fatal("baseline verb entered legacy workflow")
				return factorynative.Result{}, nil
			}, func(_ context.Context, action string) (factorynative.VersionResult, error) {
				if action != verb {
					t.Fatalf("action = %q; wanted %q", action, verb)
				}
				return factorynative.VersionResult{}, errors.New("catalog not initialized")
			})
			if code != 1 || output.Len() != 0 || !bytes.Contains(diagnostic.Bytes(), []byte("catalog not initialized")) {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, output.String(), diagnostic.String())
			}
		})
	}
}

func TestFactoryCLIBaselineReceipt(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code := runFactoryCLI(context.Background(), []string{"baseline-start"}, &output, &diagnostic, factorynative.Run,
		func(_ context.Context, action string) (factorynative.VersionResult, error) {
			return factorynative.VersionResult{SchemaVersion: factorynative.VersionReceiptSchema, SystemID: "win10-ltsc", Action: action, Version: "V0",
				BootSlot: "V0", BootNext: "000A", Verification: "sealed-metadata"}, nil
		})
	if code != 0 || output.String() != "{\"schemaVersion\":4,\"systemId\":\"win10-ltsc\",\"action\":\"baseline-start\",\"version\":\"V0\",\"draft\":false,\"previous\":\"\",\"publishedGeneration\":0,\"bootSlot\":\"V0\",\"bootNext\":\"000A\",\"verification\":\"sealed-metadata\"}\n" || diagnostic.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, output.String(), diagnostic.String())
	}
}

func TestFactoryCLIProtocolIsReadOnly(t *testing.T) {
	var output, diagnostic bytes.Buffer
	code := runFactoryCLI(context.Background(), []string{"protocol"}, &output, &diagnostic, func(context.Context, string) (factorynative.Result, error) {
		t.Fatal("protocol must not enter the disk workflow")
		return factorynative.Result{}, nil
	}, factorynative.RunVersion)
	if code != 0 || output.String() != "{\"handoffSchemaVersion\":2,\"handoffVerification\":\"sealed-metadata\"}\n" || diagnostic.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, output.String(), diagnostic.String())
	}
}

func TestFactoryCLIVersionedVerbsUseExistingWorkflow(t *testing.T) {
	for _, test := range []struct{ argument, want string }{
		{"status", "status"}, {"keep-v2", "keep"}, {"restore-v2", "restore"}, {"seal", "seal"},
		{"keep", "keep"}, {"restore", "restore"}, {"restore-v1", ""},
	} {
		t.Run(test.argument, func(t *testing.T) {
			var calls []string
			var output, diagnostic bytes.Buffer
			code := runFactoryCLI(context.Background(), []string{test.argument}, &output, &diagnostic, func(_ context.Context, mode string) (factorynative.Result, error) {
				calls = append(calls, mode)
				return factorynative.Result{Mode: mode}, nil
			}, factorynative.RunVersion)
			if test.want == "" {
				if code != 2 || len(calls) != 0 || output.Len() != 0 {
					t.Fatalf("invalid verb ran: exit %d, calls %v, stdout %q", code, calls, output.String())
				}
			} else if code != 0 || !slices.Equal(calls, []string{test.want}) || diagnostic.Len() != 0 {
				t.Fatalf("exit %d, calls %v, stderr %q", code, calls, diagnostic.String())
			}
		})
	}
}
