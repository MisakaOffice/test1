package localipc

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func TestRejectSpoofedPipeOwner(test *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		test.Fatal(err)
	}
	if user.User.Sid.IsWellKnown(windows.WinLocalSystemSid) {
		test.Skip("system is a trusted owner")
	}
	name := fmt.Sprintf(`\\.\pipe\Guestool.Fake.%d.%d`, os.Getpid(), time.Now().UnixNano())
	sid := user.User.Sid.String()
	listener, err := winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: "O:" + sid + "D:P(A;;GA;;;" + sid + ")"})
	if err != nil {
		test.Fatal(err)
	}
	defer listener.Close()
	go serveListener(test.Context(), listener, true, &testHandler{})
	ctx, cancel := context.WithTimeout(test.Context(), 2*time.Second)
	defer cancel()
	if conn, err := dialPipe(ctx, name); err != ErrUnavailable {
		if conn != nil {
			conn.Close()
		}
		test.Fatalf("untrusted owner not rejected: %v", err)
	}
}

func TestPipeAccess(test *testing.T) {
	if strings.Contains(pipeACL(true), ";;;IU") || !strings.Contains(pipeACL(false), "(A;;0x12008b;;;IU)") || !strings.Contains(pipeACL(false), "(D;;GA;;;NU)") {
		test.Fatal("incorrect pipe permissions")
	}
	if !windows.GetCurrentProcessToken().IsElevated() {
		test.Skip("service pipe requires elevation")
	}
	name := fmt.Sprintf(`\\.\pipe\Guestool.Test.%d.%d`, os.Getpid(), time.Now().UnixNano())
	listener, err := listenPipe(name, false)
	if err != nil {
		test.Fatal(err)
	}
	defer listener.Close()
	if duplicate, err := listenPipe(name, false); err == nil {
		duplicate.Close()
		test.Fatal("allowed a second listener")
	}
	go serveListener(test.Context(), listener, false, &testHandler{})
	conn, err := dialPipe(test.Context(), name)
	if err != nil {
		test.Fatal(err)
	}
	defer conn.Close()
	reply, err := exchange(test.Context(), conn, request{Op: "status"})
	if err != nil || reply.Status == nil || reply.Status.Terminal.ID != 17 {
		test.Fatalf("pipe status failed: %v", err)
	}
}
