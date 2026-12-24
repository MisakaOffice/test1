package desktopvolume

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestOfflineReasonDistinguishesEvidenceFromProbeFailure(t *testing.T) {
	readFailure := errors.New("metadata reader failed")
	for _, example := range []struct {
		name, flags, hiber, failed, want, unwanted string
		propagate                                  bool
	}{
		{"journal read failure", "0x0000", "", "journal", "无法读取", "快速启动", true},
		{"hibernation read failure", "0x0000", "present", "hiber", "无法读取休眠", "处于休眠", true},
		{"known hibernation signature", "0x0000", "hibr", "", "休眠会话", "日志损坏", false},
		{"unrecognized hibernation header", "0x0000", "other", "", "无法确认休眠文件头", "处于休眠", false},
		{"dirty NTFS bit", "0x0001 DIRTY", "", "", "脏标志", "快速启动", false},
		{"unsupported nonzero NTFS flag", "0x4000", "", "", "不支持的卷标志", "脏标志", false},
		{"cannot parse volume flags", "unknown", "", "", "无法核验", "脏标志", false},
		{"inactive hibernation file and clean journal", "0x0000", "zero", "", "", "", false},
	} {
		t.Run(example.name, func(t *testing.T) {
			run := func(tool string, args ...string) ([]byte, error) {
				switch tool {
				case "ntfs-3g.probe":
					return nil, nil
				case "ntfsinfo":
					return []byte("Volume Flags: " + example.flags + "\n"), nil
				case "ntfsls":
					if example.hiber != "" {
						return []byte("Windows\nhiberfil.sys\n"), nil
					}
					return []byte("Windows\n"), nil
				default:
					t.Fatalf("unexpected probe %s", tool)
					return nil, nil
				}
			}
			read := func(limit int, args ...string) ([]byte, error) {
				if len(args) == 1 && args[0] == "/hiberfil.sys" {
					if example.failed == "hiber" {
						return nil, readFailure
					}
					header := make([]byte, limit)
					if example.hiber != "zero" {
						copy(header, example.hiber)
					}
					return header, nil
				}
				if example.failed == "journal" {
					return nil, readFailure
				}
				return bytes.Repeat([]byte{0xff}, limit), nil
			}
			err := checkNTFSClean(run, read)
			if example.want == "" {
				if err != nil {
					t.Fatalf("clean C: rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), example.want) || strings.Contains(err.Error(), example.unwanted) || errors.Is(err, readFailure) != example.propagate {
				t.Fatalf("incorrect diagnosis: %v", err)
			}
		})
	}
}
