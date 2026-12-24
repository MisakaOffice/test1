package localipc

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestSettingsRequiresVerifiedRootPeer(test *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	if authorized(server, true) {
		test.Fatal("accepted settings connection without OS credentials")
	}
}

func TestSocketPermissionsAndCleanup(test *testing.T) {
	if os.Geteuid() != 0 {
		test.Skip("service sockets require root")
	}
	dir := filepath.Join(test.TempDir(), "guestool")
	listeners, err := listenUnix(dir, 0)
	if err != nil {
		test.Fatal(err)
	}
	defer listeners.close()
	if duplicate, err := listenUnix(dir, 0); err == nil {
		duplicate.close()
		test.Fatal("second service removed active sockets")
	}
	for path, mode := range map[string]os.FileMode{dir: 0750, filepath.Join(dir, "agent.sock"): 0660, filepath.Join(dir, "settings.sock"): 0600} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != mode {
			test.Fatalf("incorrect mode: %s", path)
		}
	}
	ctx, cancel := context.WithCancel(test.Context())
	defer cancel()
	go serveListener(ctx, listeners.desktop, false, &testHandler{})
	conn, err := dialUnix(ctx, filepath.Join(dir, "agent.sock"))
	if err != nil {
		test.Fatal(err)
	}
	defer conn.Close()
	if reply, err := exchange(ctx, conn, request{Op: "status"}); err != nil || reply.Status == nil || reply.Status.Terminal.ID != 17 {
		test.Fatalf("unix status failed: %v", err)
	}
}

func TestRejectUnsafeRuntimeDirectory(test *testing.T) {
	dir := test.TempDir()
	if err := os.Chmod(dir, 0777); err != nil {
		test.Fatal(err)
	}
	if listeners, err := listenUnix(dir, 0); err == nil {
		listeners.close()
		test.Fatal("accepted world-writable directory")
	}
}
