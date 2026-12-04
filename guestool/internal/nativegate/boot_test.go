package nativegate

import (
	"context"
	"strings"
	"testing"
)

const testPartition = "ae79b85a-e919-4992-86cf-04aafb5f2a72"

const efibootFixture = `BootCurrent: 0003
Timeout: 0 seconds
BootOrder: 0003,0017
Boot0003* CloudOS HD(1,GPT,ae79b85a-e919-4992-86cf-04aafb5f2a72,0x800,0x100000)/File(\EFI\debian\shimx64.efi)
Boot0017* Windows Boot Manager HD(1,GPT,ae79b85a-e919-4992-86cf-04aafb5f2a72,0x800,0x100000)/File(\EFI\Microsoft\Boot\bootmgfw.efi)WINDOWS
`

func TestScheduleVerifiesBothEntriesAndUsesOnlyBootNext(t *testing.T) {
	var calls []string
	got, err := Schedule(context.Background(), testPartition, "0003", "0017", func(_ context.Context, args ...string) (string, error) {
		calls = append(calls, strings.Join(args, " "))
		if len(calls) == 3 {
			return "BootNext: 0017\n" + efibootFixture, nil
		}
		return efibootFixture, nil
	})
	if err != nil || !got || strings.Join(calls, "|") != "-v|-n 0017|-v" {
		t.Fatalf("scheduled=%v err=%v calls=%v", got, err, calls)
	}
}

func TestScheduleRejectsWrongESPOrderCurrentExistingNextAndDuplicate(t *testing.T) {
	x := strings.ReplaceAll
	for name, fixture := range map[string]string{
		"different GUID":     x(efibootFixture, testPartition, "7edaa186-ec05-4925-8212-abce3d710b58"),
		"different order":    x(efibootFixture, "0003,0017", "0017,0003"),
		"different current":  x(efibootFixture, "Current: 0003", "Current: 0017"),
		"existing next":      "BootNext: 1234\n" + efibootFixture,
		"duplicate":          efibootFixture + strings.Split(strings.TrimSpace(efibootFixture), "\n")[4] + "\n",
		"wrong loader":       x(efibootFixture, "bootmgfw.efi", "fallback.efi"),
		"second device path": x(efibootFixture, `bootmgfw.efi)WINDOWS`, `bootmgfw.efi)/File(\EFI\other.efi)`),
		"ambiguous order":    x(efibootFixture, "Order: 0003,0017", "Order: 0003,0017,0003"),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Schedule(context.Background(), testPartition, "0003", "0017", func(_ context.Context, args ...string) (string, error) {
				if strings.Join(args, " ") != "-v" {
					t.Fatalf("firmware write attempted: %v", args)
				}
				return fixture, nil
			})
			if got || err == nil {
				t.Fatal("invalid boot context accepted")
			}
		})
	}
}
