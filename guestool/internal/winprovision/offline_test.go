package winprovision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testESP = "facdcfd3-2670-4348-927c-5eac840e8831"

func fixture(t *testing.T) (Request, environment, *[][]string) {
	t.Helper()
	directory := t.TempDir()
	target := filepath.Join(directory, "offline")
	config := filepath.Join(target, "Windows", "System32", "config")
	if err := os.MkdirAll(config, 0700); err != nil {
		t.Fatal(err)
	}
	hive := make([]byte, 4096)
	copy(hive, "regf")
	if err := os.WriteFile(filepath.Join(config, "SYSTEM"), hive, 0600); err != nil {
		t.Fatal(err)
	}
	pack := filepath.Join(directory, "signed")
	if err := os.Mkdir(pack, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range packageNames {
		if err := os.WriteFile(filepath.Join(pack, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	calls := [][]string{}
	opts := environment{
		verify: func(context.Context, string) (qualification, error) {
			return qualification{true, "signature_verified"}, nil
		},
		guard: func(context.Context, string) error { return nil },
		run: func(_ context.Context, program string, args ...string) (string, error) {
			calls = append(calls, append([]string{program}, args...))
			if len(args) > 3 && args[0] == "query" {
				value := "0x2"
				if args[3] == "Current" {
					value = "0x1"
				}
				if args[3] == "Start" {
					value = "0x0"
				}
				return "\r\n    " + args[3] + "    REG_DWORD    " + value + "\r\n", nil
			}
			return "", nil
		},
	}
	return Request{Root: target, Package: pack, ESP: testESP}, opts, &calls
}

func TestPreviewNeverServicesOrSelectsBoot(t *testing.T) {
	req, env, calls := fixture(t)
	result, err := provision(t.Context(), req, env)
	if err != nil || result.Status != "preview" || result.WindowsReady || result.BootNext || len(*calls) != 0 {
		t.Fatalf("result=%+v calls=%v err=%v", result, *calls, err)
	}
}

func TestApplyStagesExactPackageAndBindsOfflineDefaultSet(t *testing.T) {
	req, env, calls := fixture(t)
	req.Apply = true
	req.ConfirmRoot = req.Root
	var verified string
	env.verify = func(_ context.Context, path string) (qualification, error) {
		verified = path
		for _, name := range packageNames {
			data, err := os.ReadFile(filepath.Join(path, name))
			if err != nil || string(data) != name {
				t.Fatalf("staged bytes: %v", err)
			}
		}
		return qualification{true, "signature_verified"}, nil
	}
	result, err := provision(t.Context(), req, env)
	if err != nil || result.Status != "offline-serviced" || result.WindowsReady || result.BootNext || verified == req.Package {
		t.Fatalf("%+v %v", result, err)
	}
	if len(*calls) != 9 {
		t.Fatalf("unexpected service operations: %v", *calls)
	}
	if !slices.Contains((*calls)[0], "/Driver:"+filepath.Join(verified, packageNames[0])) || (*calls)[0][0] != "dism.exe" {
		t.Fatalf("servicing did not use verified snapshot: %v", (*calls)[0])
	}
	if _, err := os.Stat(verified); !os.IsNotExist(err) {
		t.Fatalf("staged package not removed: %v", err)
	}
	for index, call := range (*calls)[6:8] {
		component := []string{"ControlSet001", "ControlSet002"}[index]
		if !strings.Contains(call[2], `\`+component+`\Services\CloudOSLayerDisk\Parameters`) || !slices.Contains(call, testESP) {
			t.Fatalf("incorrect binding: %v", call)
		}
	}
	if (*calls)[8][1] != "unload" {
		t.Fatal("offline hive not unloaded")
	}
}

func TestStagedButNotBootStartServiceIsNotReportedAsInstalled(t *testing.T) {
	req, env, calls := fixture(t)
	req.Apply = true
	req.ConfirmRoot = req.Root
	original := env.run
	env.run = func(ctx context.Context, program string, args ...string) (string, error) {
		out, err := original(ctx, program, args...)
		if len(args) > 3 && args[0] == "query" && args[3] == "Start" {
			return "Start  REG_DWORD  0x3", nil
		}
		return out, err
	}
	result, err := provision(t.Context(), req, env)
	if err == nil || result.Status != "partial" {
		t.Fatalf("reported non-boot driver as configured: %+v, %v", result, err)
	}
	for _, call := range *calls {
		if call[1] == "add" {
			t.Fatalf("created configuration for absent boot driver: %v", call)
		}
	}
}

func TestApplyBlocksUntrustedWrongTargetsAndMissingConfirmation(t *testing.T) {
	for _, kind := range []string{"signature", "target", "confirmation", "uuid", "hive"} {
		t.Run(kind, func(t *testing.T) {
			req, env, calls := fixture(t)
			req.Apply = true
			req.ConfirmRoot = req.Root
			switch kind {
			case "signature":
				env.verify = func(context.Context, string) (qualification, error) {
					return qualification{false, "signature_rejected"}, nil
				}
			case "target":
				env.guard = func(context.Context, string) error { return errors.New("not WinPE") }
			case "confirmation":
				req.ConfirmRoot = ""
			case "uuid":
				req.ESP = "00000000-0000-0000-0000-000000000000"
			case "hive":
				if err := os.Remove(filepath.Join(req.Root, "Windows", "System32", "config", "SYSTEM")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := provision(t.Context(), req, env); err == nil || len(*calls) != 0 {
				t.Fatalf("%s reached servicing: %v, %v", kind, *calls, err)
			}
		})
	}
}

func TestAbortedProvisionUnloadsOfflineHive(t *testing.T) {
	req, env, calls := fixture(t)
	req.Apply = true
	req.ConfirmRoot = req.Root
	original := env.run
	env.run = func(ctx context.Context, program string, args ...string) (string, error) {
		out, err := original(ctx, program, args...)
		if args[0] == "query" {
			return "", errors.New("Select unreadable")
		}
		return out, err
	}
	result, err := provision(t.Context(), req, env)
	if err == nil || result.Status != "partial" || (*calls)[len(*calls)-1][1] != "unload" {
		t.Fatalf("result=%+v calls=%v err=%v", result, *calls, err)
	}
}
