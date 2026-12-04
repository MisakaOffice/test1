package disklayout

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func verifyDebianBootSource(ctx context.Context, root *os.Root, source *os.File, boot debianBoot) error {
	for _, artifact := range []struct {
		pkg, path string
	}{
		{"shim-signed", debianShimPath},
		{"grub-efi-amd64-signed", debianGRUBPath},
		{"linux-image-" + boot.version, "boot/vmlinuz-" + boot.version},
	} {
		if err := verifyDebianPackageFile(ctx, root, source, artifact.pkg, artifact.path); err != nil {
			return fmt.Errorf("verify trusted Debian source %s: %w", artifact.path, err)
		}
		file, err := root.Open(artifact.path)
		if err != nil {
			return err
		}
		command := exec.CommandContext(ctx, "/usr/bin/sbverify", "--list", "/proc/self/fd/3")
		command.ExtraFiles = []*os.File{file}
		command.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
		output, runErr := command.CombinedOutput()
		file.Close()
		if err := ctx.Err(); err != nil {
			return err
		}
		listing := string(output)
		_, issuers := strings.CutPrefix(listing, "image signature issuers:\n - ")
		if runErr != nil || (!issuers && !strings.Contains(listing, "\nimage signature issuers:\n - ")) ||
			!strings.Contains(listing, "image signature certificates:\n - subject:") || strings.Contains(listing, "Unable to parse signature data") {
			return fmt.Errorf("cannot read Authenticode signature for %s: %.400s", artifact.path, output)
		}
	}
	return ctx.Err()
}

func verifyDebianPackageFile(ctx context.Context, root *os.Root, source *os.File, pkg, name string) error {
	command := exec.CommandContext(ctx, "/usr/bin/dpkg-query", "--admindir=/proc/self/fd/3/var/lib/dpkg", "--show", "--showformat=${db:Status-Status}\t${Architecture}\n", pkg)
	command.ExtraFiles = []*os.File{source}
	command.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	output, err := command.Output()
	if err != nil || strings.TrimSpace(string(output)) != "installed\tamd64" {
		return fmt.Errorf("package %s is not installed in the source's Debian package database", pkg)
	}
	data, err := root.ReadFile("var/lib/dpkg/info/" + pkg + ".md5sums")
	if errors.Is(err, os.ErrNotExist) {
		data, err = root.ReadFile("var/lib/dpkg/info/" + pkg + ":amd64.md5sums")
	}
	if err != nil {
		return err
	}
	return verifyBootPackageChecksum(root, data, name)
}
