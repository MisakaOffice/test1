package factorynative

import (
	"errors"
	"fmt"
	"testing"
)

func TestBookwormNTFSLSVersionAcceptsOnlyKnownDiagnosticExit(t *testing.T) {
	const version = "\nntfsls v2022.10.3 (libntfs-3g) - Display information about an NTFS Volume.\n\n"
	const upstreamFooter = `Copyright (c) 2003 Lode Leroy
Copyright (c) 2003-2005 Anton Altaparmakov
Copyright (c) 2003 Richard Russon
Copyright (c) 2004 Carmelo Kintana
Copyright (c) 2004 Giang Nguyen

This program is free software, released under the GNU General Public License
and you are welcome to redistribute it under certain conditions.  It comes with
ABSOLUTELY NO WARRANTY; for details read the GNU General Public License to be
found in the file "COPYING" distributed with this program, or online at:
http://www.gnu.org/copyleft/gpl.html

Developers' email address: ntfs-3g-devel@lists.sf.net
News, support and information:  https://github.com/tuxera/ntfs-3g/
`
	for _, fixture := range []struct {
		name, output, stderr string
		code                 int
		overflow             bool
		contextError         error
		wantOK               bool
	}{
		{name: "Bookworm version exits one", output: version, code: 1, wantOK: true},
		{name: "full upstream banner", output: version + upstreamFooter, code: 1, wantOK: true},
		{name: "zero version", output: version, wantOK: true},
		{name: "not another exit code", output: version, code: 2},
		{name: "not another version", output: "ntfsls v2022.10.30 (libntfs-3g) - Display information about an NTFS Volume.", code: 1},
		{name: "not a prefix", output: "error: " + version, code: 1},
		{name: "no extra diagnostics", output: version + "failed to read device", code: 1},
		{name: "no stderr diagnostics", output: version, stderr: "unexpected warning", code: 1},
		{name: "bounded output", output: version, code: 1, overflow: true},
		{name: "no timeout fallback", output: version, code: 1, contextError: errors.New("timeout")},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if (checkNTFSLSVersion(fixture.output, fixture.stderr, fixture.code, fixture.overflow, fixture.contextError) == nil) != fixture.wantOK {
				t.Fatalf("unexpected verdict: %+v", fixture)
			}
		})
	}
}

func TestDriverDiagnosticsSeparatesNormalUnmountFromFailure(t *testing.T) {
	const device = "/dev/sda4"
	const options = "ro,no_detach,norecover,noatime,nosuid,nodev,noexec,uid=0,gid=0,umask=0077,permissions,windows_names,posix_nlink"
	logs := fmt.Sprintf("Version 2022.10.3 integrated FUSE 28\nMounted %s (Read-Only, label \"WINCACHE\", NTFS 3.1)\nCmdline options: %s\nMount options: ro,fsname=%s\nGlobal ownership and permissions enforced, configuration type 7\nUnmounting %s (WINCACHE)\n", device, options, device, device)
	if err := checkDriverLogs(logs, device, "ro", options); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"Failed to close volume /dev/sda4", "metadata corruption", "Falling back to read-only", "Unknown option norecover"} {
		if err := checkDriverLogs(logs+line, device, "ro", options); err == nil {
			t.Fatalf("ignored driver error %q", line)
		}
	}
}

func TestAuditedVersionBannerCanBeOnStderrWithoutAllowingWarnings(t *testing.T) {
	const banner = "ntfs-3g.probe 2022.10.3 - Probe NTFS volume mountability"
	if err := checkNTFSVersion("ntfs-3g.probe", banner, "", "\n"+banner+"\nUsage: ...\n"); err != nil {
		t.Fatal(err)
	}
	if err := checkNTFSVersion("ntfs-3g.probe", banner, "", banner+"\nWarning: invalid state\n"); err == nil {
		t.Fatal("accepted a warning on version output")
	}
}
