package main

import (
	"context"
	"errors"
	"fmt"
	"syscall"
	"unsafe"

	"clouddesktop/guestool/internal/agent"
)

const (
	serviceOwnProcess = 0x10
	stateStopped      = 1
	stateStartPending = 2
	stateStopPending  = 3
	stateRunning      = 4
	controlStop       = 1
	controlQuery      = 4
	controlShutdown   = 5
	acceptStop        = 1
	acceptShutdown    = 4
)

type serviceStatus struct {
	serviceType, state, accepted, exitCode, specificCode, checkpoint, waitHint uint32
}

func dispatchService(name, path string) error {
	serviceName, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	library := syscall.NewLazyDLL("advapi32.dll")
	dispatch := library.NewProc("StartServiceCtrlDispatcherW")
	register := library.NewProc("RegisterServiceCtrlHandlerExW")
	setStatus := library.NewProc("SetServiceStatus")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handler := syscall.NewCallback(func(control, _ uint32, _ uintptr, _ uintptr) uintptr {
		switch control {
		case controlStop, controlShutdown:
			cancel()
		case controlQuery:
		default:
			return 120
		}
		return 0
	})
	result := make(chan error, 1)
	entry := syscall.NewCallback(func(_ uint32, _ uintptr) uintptr {
		handle, _, callErr := register.Call(uintptr(unsafe.Pointer(serviceName)), handler, 0)
		if handle == 0 {
			result <- fmt.Errorf("RegisterServiceCtrlHandlerExW: %w", callErr)
			return 0
		}
		result <- runService(ctx, path, func(status serviceStatus) error {
			if ok, _, callErr := setStatus.Call(handle, uintptr(unsafe.Pointer(&status))); ok == 0 {
				return fmt.Errorf("SetServiceStatus: %w", callErr)
			}
			return nil
		})
		return 0
	})
	table := [...]struct {
		name *uint16
		main uintptr
	}{{serviceName, entry}, {}}
	if ok, _, callErr := dispatch.Call(uintptr(unsafe.Pointer(&table[0]))); ok == 0 {
		return fmt.Errorf("StartServiceCtrlDispatcherW: %w", callErr)
	}
	return <-result
}

func runService(ctx context.Context, path string, publish func(serviceStatus) error) (err error) {
	defer func() {
		status := serviceStatus{serviceType: serviceOwnProcess, state: stateStopped}
		if err != nil {
			status.exitCode, status.specificCode = 1066, 1
		}
		err = errors.Join(err, publish(status))
	}()
	if err := publish(serviceStatus{serviceType: serviceOwnProcess, state: stateStartPending, checkpoint: 1, waitHint: 10000}); err != nil {
		return err
	}
	config, err := agent.LoadConfig(path)
	if err != nil {
		return err
	}
	if err := publish(serviceStatus{serviceType: serviceOwnProcess, state: stateRunning, accepted: acceptStop | acceptShutdown}); err != nil {
		return err
	}
	err = agent.Run(ctx, config)
	return errors.Join(err, publish(serviceStatus{serviceType: serviceOwnProcess, state: stateStopPending, checkpoint: 1, waitHint: 10000}))
}
