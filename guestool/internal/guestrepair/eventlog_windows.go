package guestrepair

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const (
	eventTypeError       = 1
	eventTypeWarning     = 2
	eventTypeInformation = 4
)

var (
	registerEventSource = advapi32.NewProc("RegisterEventSourceW")
	deregisterSource    = advapi32.NewProc("DeregisterEventSource")
	reportEvent         = advapi32.NewProc("ReportEventW")
)

type serviceLog uintptr

func openServiceLog(name *uint16) serviceLog {
	handle, _, _ := registerEventSource.Call(0, uintptr(unsafe.Pointer(name)))
	return serviceLog(handle)
}

func (logger serviceLog) close() {
	if logger != 0 {
		deregisterSource.Call(uintptr(logger))
	}
}

func (logger serviceLog) info(message string) {
	logger.report(eventTypeInformation, message)
}

func (logger serviceLog) warn(message string) {
	logger.report(eventTypeWarning, message)
}

func (logger serviceLog) failure(failure error) {
	if failure != nil {
		logger.report(eventTypeError, failure.Error())
	}
}

func (logger serviceLog) report(eventType uint16, message string) {
	if logger != 0 {
		text, err := syscall.UTF16PtrFromString(message)
		if err == nil {
			strings := [1]*uint16{text}
			if ok, _, _ := reportEvent.Call(uintptr(logger), uintptr(eventType), 0, 1, 0, 1, 0, uintptr(unsafe.Pointer(&strings[0])), 0); ok != 0 {
				return
			}
		}
	}
	fmt.Fprintln(os.Stderr, ServiceName+": "+message)
}
