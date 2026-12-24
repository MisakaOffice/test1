package linuximage

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInitSelectsWorkLayer(t *testing.T) {
	shell, err := exec.LookPath("sh")
	if err != nil && runtime.GOOS == "windows" {
		shell, err = exec.LookPath(filepath.Join(os.Getenv("ProgramFiles"), "Git", "usr", "bin", "sh.exe"))
	}
	if err != nil {
		t.Skip("script execution requires POSIX sh (or Git for Windows)")
	}
	parser, _, found := strings.Cut(initScript, "\n[ -d /sys/firmware/efi ]")
	if !found {
		t.Fatal("missing cmdline parser")
	}
	_, parser, found = strings.Cut(parser, "mount -t devtmpfs devtmpfs /dev\n")
	if !found {
		t.Fatal("missing early boot mounts")
	}
	_, branch, found := strings.Cut(initScript, "\nboot)\n")
	if !found {
		t.Fatal("missing boot phase")
	}
	branch, _, found = strings.Cut(branch, "  exec switch_root /newroot /sbin/init")
	if !found {
		t.Fatal("missing root handoff")
	}
	branch = strings.ReplaceAll(branch, "/host/instances/", "instances/")
	const stubs = `set -eu
PATH=/no-guest-commands
device=fixture instance=unset mode=unset
cat() { echo "$1" >/dev/null; echo "$cmdline"; }
fail() { echo "DENIED $*"; exit 1; }
blkid() { :; }
sed() { echo ` + fixtureUUID + `; }
losetup() { echo loop; }
mount() { echo "mount $*"; if [ "$*" = "$reject_mount" ]; then return 1; fi; }
mkdir() { echo "mkdir $*"; }
umount() { :; }
`
	const tmpMount = "-t tmpfs -o size=16m,mode=0700 tmpfs /session"
	for _, tc := range []struct {
		name, instance, mode string
		rejectTmp, wantError bool
	}{
		{"restore", "alpha", "restore", false, false}, {"persist", "beta", "persist", false, false},
		{"unknown-mode", "alpha", "typo", false, true}, {"no-mode", "beta", "", false, true},
		{"unknown-instance", "../alpha", "restore", false, true}, {"tmpfs-failure", "alpha", "restore", true, true},
		{"missing-persistent-dirs", "alpha", "persist", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for _, dir := range []string{"instances/alpha", "instances/beta/upper", "instances/beta/work"} {
				if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
					t.Fatal(err)
				}
			}
			for _, instance := range []string{"alpha", "beta"} {
				if err := os.WriteFile(filepath.Join(root, "instances", instance, "root.ext4"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmdline := "qa.instance=" + tc.instance
			if tc.mode != "" {
				cmdline += " qa.mode=" + tc.mode
			}
			rejected := ""
			if tc.rejectTmp {
				rejected = tmpMount
			}
			command := exec.Command(shell, "-c", stubs+parser+"\n"+branch+"\necho HANDOFF")
			command.Dir = root
			command.Env = append(os.Environ(), "cmdline="+cmdline, "reject_mount="+rejected)
			output, err := command.CombinedOutput()
			log := string(output)
			if (err != nil) != tc.wantError {
				t.Fatalf("error=%v, output:\n%s", err, log)
			}
			if tc.wantError {
				if strings.Contains(log, "mount -t overlay") || strings.Contains(log, "HANDOFF") {
					t.Fatalf("unsafe continuation:\n%s", log)
				}
				switch {
				case tc.rejectTmp:
					if !strings.Contains(log, "mount "+tmpMount+"\n") {
						t.Fatalf("did not attempt tmpfs: %s", log)
					}
				case tc.name == "missing-persistent-dirs":
					if !strings.Contains(log, "DENIED missing-persistent-layer") {
						t.Fatalf("unexpected refusal: %s", log)
					}
				default:
					if !strings.Contains(log, "DENIED") || strings.Contains(log, "mount -t ext4") {
						t.Fatalf("invalid selector not rejected before mount: %s", log)
					}
				}
				return
			}
			layer := "instances/beta"
			if tc.mode == "restore" {
				layer = "/session"
				for _, expected := range []string{"mount " + tmpMount, "mkdir /session/upper /session/work", "mount --move /session /newroot/run/session", "mount -t ext4 -o ro,noload fixture /host"} {
					if !strings.Contains(log, expected+"\n") {
						t.Fatalf("missing %q:\n%s", expected, log)
					}
				}
			} else if strings.Contains(log, "/session") || !strings.Contains(log, "mount -t ext4 -o rw,noatime fixture /host\n") {
				t.Fatalf("wrong persistent backing:\n%s", log)
			}
			if !strings.Contains(log, "mount -t overlay -o lowerdir=/lower,upperdir="+layer+"/upper,workdir="+layer+"/work overlay /newroot\n") || !strings.Contains(log, "HANDOFF") {
				t.Fatalf("wrong overlay:\n%s", log)
			}
		})
	}
}
