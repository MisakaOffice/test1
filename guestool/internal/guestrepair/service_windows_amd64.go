package guestrepair

import (
	"errors"
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	controlStop        = 1
	controlInterrogate = 4
	controlShutdown    = 5

	stateStopped      = 1
	stateStartPending = 2
	stateStopPending  = 3
	stateRunning      = 4
	acceptControls    = 0x01 | 0x04

	settleDelay = 15 * time.Second
)

var (
	startDispatcherProc = advapi32.NewProc("StartServiceCtrlDispatcherW")
	registerHandlerProc = advapi32.NewProc("RegisterServiceCtrlHandlerExW")
	setServiceStatus    = advapi32.NewProc("SetServiceStatus")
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
	stopping sync.Once
	result   error
}

func RunService() error {
	name, _ := syscall.UTF16PtrFromString(ServiceName)
	service := &serviceRuntime{name: name, stop: make(chan struct{})}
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
	defer func() { logger.failure(err) }()
	if err := enablePrivileges("SeSystemEnvironmentPrivilege", "SeShutdownPrivilege"); err != nil {
		return err
	}
	if err := service.setStatus(stateRunning, nil); err != nil {
		return err
	}
	if hardenErr := hardenPowerSettings(); hardenErr != nil {
		logger.warn("power hardening incomplete: " + hardenErr.Error())
	}
	data, err := readIntentVariable()
	if errors.Is(err, errIntentAbsent) {
		logger.info("no CloudOS repair intent present; nothing to do")
		return service.setStatus(stateStopPending, nil)
	}
	if err != nil {
		return err
	}
	systemID, ok := ParseIntent(data)
	if !ok {
		logger.warn(fmt.Sprintf("CloudOSBootIntent present but not a repair intent (%d bytes); leaving it untouched", len(data)))
		return service.setStatus(stateStopPending, nil)
	}
	logger.info("CloudOS repair intent for system " + systemID + " detected; waiting for volumes to settle")
	timer := time.NewTimer(settleDelay)
	defer timer.Stop()
	select {
	case <-service.stop:
		logger.warn("stop requested before repair handoff completed; intent left in place")
		return service.setStatus(stateStopPending, nil)
	case <-timer.C:
	}
	if err := deleteIntentVariable(); err != nil {
		return errors.Join(fmt.Errorf("repair intent not cleared, reboot skipped: %w", err), service.setStatus(stateStopPending, nil))
	}
	logger.info("CloudOS repair intent cleared; requesting planned reboot")
	if err := rebootForRepair(); err != nil {
		return errors.Join(err, service.setStatus(stateStopPending, nil))
	}
	return service.setStatus(stateStopPending, nil)
}

func (service *serviceRuntime) control(control, _ uint32, _ uintptr, _ uintptr) uintptr {
	switch control {
	case controlStop, controlShutdown:
		service.stopping.Do(func() { close(service.stop) })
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
