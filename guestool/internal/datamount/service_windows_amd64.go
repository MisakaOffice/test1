package datamount

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const ServiceName = "CloudOSDataMount"

const (
	controlStop          = 1
	controlInterrogate   = 4
	controlShutdown      = 5
	controlPowerEvent    = 13
	controlSessionChange = 14
	controlPreshutdown   = 15

	stateStopped      = 1
	stateStartPending = 2
	stateStopPending  = 3
	stateRunning      = 4
	acceptControls    = 0x01 | 0x04 | 0x40 | 0x80 | 0x100
)

var (
	startDispatcherProc = advapi32.NewProc("StartServiceCtrlDispatcherW")
	registerHandlerProc = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	setServiceStatus    = advapi32.NewProc("SetServiceStatus")
	lookupPrivilege     = advapi32.NewProc("LookupPrivilegeValueW")
	adjustPrivileges    = advapi32.NewProc("AdjustTokenPrivileges")
	registerEventSource = advapi32.NewProc("RegisterEventSourceW")
	deregisterSource    = advapi32.NewProc("DeregisterEventSource")
	reportEvent         = advapi32.NewProc("ReportEventW")
)

type serviceStatus struct {
	serviceType, state, accepted, exitCode, specificCode, checkpoint, waitHint uint32
}

type serviceRuntime struct {
	name     *uint16
	handle   uintptr
	status   serviceStatus
	statusMu sync.Mutex
	stop     chan struct{}
	wake     chan struct{}
	stopping sync.Once
	revision atomic.Uint64
	result   error
}

func RunService() error {
	name, _ := syscall.UTF16PtrFromString(ServiceName)
	service := &serviceRuntime{name: name, stop: make(chan struct{}), wake: make(chan struct{}, 1)}
	type tableEntry struct {
		name *uint16
		main uintptr
	}
	main := syscall.NewCallback(func(_ uint32, _ uintptr) uintptr {
		result := service.run()
		service.statusMu.Lock()
		service.result = result
		service.statusMu.Unlock()
		return 0
	})
	table := [...]tableEntry{{name: name, main: main}, {}}
	ok, _, err := startDispatcherProc.Call(uintptr(unsafe.Pointer(&table[0])))
	if ok == 0 {
		return winError("StartServiceCtrlDispatcherW (SCM only)", err)
	}
	service.statusMu.Lock()
	defer service.statusMu.Unlock()
	return service.result
}

func (service *serviceRuntime) run() (err error) {
	callback := syscall.NewCallback(service.control)
	handle, _, callErr := registerHandlerProc.Call(uintptr(unsafe.Pointer(service.name)), callback, 0)
	if handle == 0 {
		return winError("RegisterServiceCtrlHandlerExW", callErr)
	}
	service.statusMu.Lock()
	service.handle = handle
	service.statusMu.Unlock()
	defer func() {
		err = errors.Join(err, service.setStatus(stateStopped, err))
	}()
	if err := service.setStatus(stateStartPending, nil); err != nil {
		return err
	}
	logger := openServiceLog(service.name)
	defer logger.close()
	defer func() { logger.write(err) }()
	config, present, err := loadConfiguration()
	if err != nil {
		return err
	}
	defer clear(config.key)
	if present {
		if err := enableServicePrivileges(); err != nil {
			return err
		}
	}
	if err := service.setStatus(stateRunning, nil); err != nil {
		return err
	}
	if !present {
		<-service.stop
		return service.setStatus(stateStopPending, nil)
	}
	native := &windowsBackend{config: config, revision: &service.revision}
	controller := &controller{native: native, cachePARTUUID: config.cachePARTUUID}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var lastError string
	for {
		select {
		case <-service.stop:
			statusErr := service.setStatus(stateStopPending, nil)
			return errors.Join(statusErr, controller.stop())
		default:
		}
		if err := controller.tick(); err != nil {
			if message := err.Error(); message != lastError {
				logger.write(err)
				lastError = message
			}
		} else {
			lastError = ""
		}
		select {
		case <-service.stop:
		case <-service.wake:
		case <-ticker.C:
		}
	}
}

func (service *serviceRuntime) control(control, event uint32, _ uintptr, _ uintptr) uintptr {
	switch control {
	case controlStop, controlShutdown, controlPreshutdown:
		service.revision.Add(1)
		service.stopping.Do(func() { close(service.stop) })
	case controlSessionChange:
		service.signalSessionChange()
	case controlPowerEvent:
		if event == 4 || event == 6 || event == 7 || event == 18 {
			service.signalSessionChange()
		}
	case controlInterrogate:
		service.statusMu.Lock()
		defer service.statusMu.Unlock()
		if ok, _, err := setServiceStatus.Call(service.handle, uintptr(unsafe.Pointer(&service.status))); ok == 0 {
			if code, valid := err.(syscall.Errno); valid {
				return uintptr(code)
			}
			return 1
		}
	default:
		return 120
	}
	return 0
}

func (service *serviceRuntime) signalSessionChange() {
	service.revision.Add(1)
	select {
	case service.wake <- struct{}{}:
	default:
	}
}

func (service *serviceRuntime) setStatus(state uint32, failure error) error {
	service.statusMu.Lock()
	defer service.statusMu.Unlock()
	status := serviceStatus{serviceType: 0x10, state: state}
	switch state {
	case stateRunning:
		status.accepted = acceptControls
	case stateStartPending, stateStopPending:
		status.checkpoint, status.waitHint = 1, 15000
	case stateStopped:
		if failure != nil {
			status.exitCode, status.specificCode = 1066, 1
		}
	}
	service.status = status
	ok, _, err := setServiceStatus.Call(service.handle, uintptr(unsafe.Pointer(&service.status)))
	if ok == 0 {
		return winError("SetServiceStatus", err)
	}
	return nil
}

func enableServicePrivileges() (err error) {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return err
	}
	var token syscall.Token
	if err := syscall.OpenProcessToken(process, syscall.TOKEN_QUERY|syscall.TOKEN_ADJUST_PRIVILEGES, &token); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, token.Close()) }()
	user, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	sid, err := user.User.Sid.String()
	if err != nil || sid != localSystemSID {
		return errors.New("configured CloudOSDataMount must run as LocalSystem")
	}
	for _, privilege := range []string{"SeTcbPrivilege", "SeManageVolumePrivilege"} {
		name, _ := syscall.UTF16PtrFromString(privilege)
		value := [4]uint32{1, 0, 0, 2}
		ok, _, callErr := lookupPrivilege.Call(0, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&value[1])))
		if ok == 0 {
			return winError("LookupPrivilegeValueW", callErr)
		}
		ok, _, callErr = adjustPrivileges.Call(uintptr(token), 0, uintptr(unsafe.Pointer(&value[0])), 0, 0, 0)
		if ok == 0 || !errors.Is(callErr, syscall.Errno(0)) {
			return winError("enable "+privilege, callErr)
		}
	}
	return nil
}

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

func (logger serviceLog) write(failure error) {
	if failure == nil {
		return
	}
	if logger != 0 {
		message, err := syscall.UTF16PtrFromString(failure.Error())
		if err == nil {
			strings := [1]*uint16{message}
			if ok, _, _ := reportEvent.Call(uintptr(logger), 2, 0, 1, 0, 1, 0, uintptr(unsafe.Pointer(&strings[0])), 0); ok != 0 {
				return
			}
		}
	}
	fmt.Fprintln(os.Stderr, ServiceName+": "+failure.Error())
}
