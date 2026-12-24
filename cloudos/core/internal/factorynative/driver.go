package factorynative

import (
	"fmt"
	"strings"
)

func checkNTFSLSVersion(stdout, stderr string, code int, overflow bool, contextErr error) error {
	const expected = "ntfsls v2022.10.3 (libntfs-3g) - Display information about an NTFS Volume."
	if contextErr != nil || overflow || (code != 0 && code != 1) || stderr != "" {
		return fmt.Errorf("unexpected ntfsls version status %d: %v %.300s", code, contextErr, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if lines[0] != expected {
		return errorsUnexpectedVersion(stdout)
	}
	seen := map[string]bool{}
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if seen[line] {
			return errorsUnexpectedVersion(stdout)
		}
		seen[line] = true
		switch line {
		case "Copyright (c) 2003 Lode Leroy", "Copyright (c) 2003-2005 Anton Altaparmakov", "Copyright (c) 2003 Richard Russon",
			"Copyright (c) 2004 Carmelo Kintana", "Copyright (c) 2004 Giang Nguyen",
			"This program is free software, released under the GNU General Public License",
			"and you are welcome to redistribute it under certain conditions.  It comes with",
			"ABSOLUTELY NO WARRANTY; for details read the GNU General Public License to be",
			`found in the file "COPYING" distributed with this program, or online at:`, "http://www.gnu.org/copyleft/gpl.html",
			"Developers' email address: ntfs-3g-devel@lists.sf.net",
			"News, support and information:  https://github.com/tuxera/ntfs-3g/":
		default:
			return errorsUnexpectedVersion(stdout)
		}
	}
	return nil
}

func checkNTFSVersion(tool, banner, stdout, stderr string) error {
	if stdout != "" && stderr != "" {
		return fmt.Errorf("%s version unexpectedly used both output streams", tool)
	}
	text := strings.TrimSpace(stdout + stderr)
	first, _, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(first, banner) || (len(first) > len(banner) && first[len(banner)] != ' ') {
		return fmt.Errorf("%s did not report the audited ntfs-3g 2022.10.3 version: %.300s", tool, text)
	}
	for _, line := range strings.Split(text, "\n") {
		lower := strings.ToLower(strings.TrimSpace(line))
		for _, prefix := range []string{"error", "warning", "failed", "fatal", "corrupt", "unknown"} {
			if strings.HasPrefix(lower, prefix) {
				return fmt.Errorf("%s version produced an error or warning: %.300s", tool, line)
			}
		}
	}
	return nil
}

func errorsUnexpectedVersion(stdout string) error {
	return fmt.Errorf("unexpected ntfsls version output: %.300s", stdout)
}

func checkDriverLogs(logs, device, mode, options string) error {
	access := "Read-Only"
	if mode == "rw" {
		access = "Read-Write"
	}
	for _, line := range strings.Split(logs, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "Version 2022.10.3 "):
		case line == fmt.Sprintf("Mounted %s (%s, label %q, NTFS 3.1)", device, access, cacheLabel):
		case line == "Cmdline options: "+options:
		case strings.HasPrefix(line, "Mount options: ") && strings.Contains(line, "fsname="+device):
		case strings.HasPrefix(line, "Global ownership and permissions enforced, configuration type "):
		case line == fmt.Sprintf("Unmounting %s (%s)", device, cacheLabel):
		default:
			return fmt.Errorf("unexpected ntfs-3g mount or teardown diagnostic: %.300s", line)
		}
	}
	return nil
}
