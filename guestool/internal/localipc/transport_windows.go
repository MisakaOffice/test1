package localipc

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

const (
	desktopPipe  = `\\.\pipe\Guestool.Agent`
	settingsPipe = `\\.\pipe\Guestool.Settings`
)

func pipeACL(privileged bool) string {
	acl := "D:P(D;;GA;;;NU)(A;;GA;;;SY)(A;;GA;;;BA)"
	if !privileged {
		acl += "(A;;0x12008b;;;IU)"
	}
	return acl
}

func listenPipe(name string, privileged bool) (net.Listener, error) {
	return winio.ListenPipe(name, &winio.PipeConfig{SecurityDescriptor: pipeACL(privileged)})
}

func authorized(conn net.Conn, privileged bool) bool {
	return !privileged || conn.LocalAddr().String() == settingsPipe
}

func listen() (endpoints, error) {
	desktop, err := listenPipe(desktopPipe, false)
	if err != nil {
		return endpoints{}, err
	}
	settings, err := listenPipe(settingsPipe, true)
	if err != nil {
		desktop.Close()
		return endpoints{}, err
	}
	return endpoints{desktop: desktop, settings: settings}, nil
}

func dial(ctx context.Context, privileged bool) (net.Conn, error) {
	if privileged {
		return dialPipe(ctx, settingsPipe)
	}
	return dialPipe(ctx, desktopPipe)
}

func dialPipe(ctx context.Context, name string) (net.Conn, error) {
	conn, err := winio.DialPipeAccess(ctx, name, windows.GENERIC_READ|windows.FILE_WRITE_DATA)
	if err != nil {
		return nil, err
	}
	handle := windows.Handle(conn.(interface{ Fd() uintptr }).Fd())
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err == nil {
		owner, _, err := descriptor.Owner()
		if err == nil && owner != nil && (owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
			return conn, nil
		}
	}
	conn.Close()
	return nil, ErrUnavailable
}
