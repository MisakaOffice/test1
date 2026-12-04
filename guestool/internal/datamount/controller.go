package datamount

import (
	"errors"
	"fmt"
)

var errHandoffNotReady = errors.New("P4 is not ready")

type session struct {
	id       uint32
	sid      string
	authID   uint64
	revision uint64
}

type selection struct {
	cachePARTUUID string
	hostVolume    string
	ownerID       string
	windowsSID    string
	diskID        string
	dataPARTUUID  string
}

type pendingClaim interface {
	selected() selection
	consume() error
	close() error
}

type virtualDisk interface {
	attach() error
	attachedDevice() (string, error)
	detach() error
	close() error
}

type backend interface {
	activeSession() (session, error)
	readHandoff() (pendingClaim, error)
	driveFree(session) error
	openDisk(selection) (virtualDisk, error)
	resolveVolume(device, partition, sid string) (string, error)
	mapDrive(volume string) error
	verifyDrive(session, string) error
	unmapDrive(volume string) error
}

type controller struct {
	native        backend
	cachePARTUUID string
	decided       bool
	mounted       *attachment
}

type attachment struct {
	session  session
	disk     virtualDisk
	attached bool
	volume   string
}

func (service *controller) tick() error {
	if service.mounted != nil {
		mounted := service.mounted
		active, err := service.native.activeSession()
		if err != nil || active != mounted.session {
			return errors.Join(err, service.stop())
		}
		if err := service.native.verifyDrive(active, mounted.volume); err != nil {
			return errors.Join(err, service.stop())
		}
		return nil
	}
	if service.decided {
		return nil
	}
	active, err := service.native.activeSession()
	if err != nil || active.sid == "" {
		return err
	}
	claim, err := service.native.readHandoff()
	if errors.Is(err, errHandoffNotReady) {
		return nil
	}
	if err != nil {
		return err
	}
	if claim == nil {
		service.decided = true
		return nil
	}
	requested, err := service.claimFor(active, claim)
	if err != nil {
		return err
	}
	if err := service.requireSession(active); err != nil {
		return err
	}
	return service.mount(active, requested)
}

func (service *controller) claimFor(active session, claim pendingClaim) (requested selection, err error) {
	defer func() { err = errors.Join(err, claim.close()) }()
	requested = claim.selected()
	if requested.cachePARTUUID != service.cachePARTUUID || requested.windowsSID != active.sid {
		return selection{}, errors.New("handoff does not match the configured P4 or active Windows SID")
	}
	if err := service.requireSession(active); err != nil {
		return selection{}, err
	}
	service.decided = true
	if err := claim.consume(); err != nil {
		return selection{}, fmt.Errorf("consume handoff: %w", err)
	}
	return requested, nil
}

func (service *controller) mount(active session, requested selection) (err error) {
	if err := service.native.driveFree(active); err != nil {
		return err
	}
	disk, err := service.native.openDisk(requested)
	if err != nil {
		return err
	}
	mount := &attachment{session: active, disk: disk}
	defer func() {
		if service.mounted != mount {
			err = errors.Join(err, service.release(mount))
		}
	}()
	if err := disk.attach(); err != nil {
		return err
	}
	mount.attached = true
	device, err := disk.attachedDevice()
	if err != nil {
		return err
	}
	volume, err := service.native.resolveVolume(device, requested.dataPARTUUID, active.sid)
	if err != nil {
		return err
	}
	if err := service.requireSession(active); err != nil {
		return err
	}
	if err := service.native.driveFree(active); err != nil {
		return err
	}
	if err := service.native.mapDrive(volume); err != nil {
		return err
	}
	mount.volume = volume
	if err := service.native.verifyDrive(active, volume); err != nil {
		return err
	}
	if err := service.requireSession(active); err != nil {
		return err
	}
	service.mounted = mount
	return nil
}

func (service *controller) requireSession(want session) error {
	current, err := service.native.activeSession()
	if err != nil {
		return err
	}
	if current != want {
		return errors.New("active Windows session changed")
	}
	return nil
}

func (service *controller) release(mount *attachment) error {
	var unmapErr, detachErr error
	if mount.volume != "" {
		unmapErr = service.native.unmapDrive(mount.volume)
	}
	if mount.attached {
		detachErr = mount.disk.detach()
	}
	return errors.Join(unmapErr, detachErr, mount.disk.close())
}

func (service *controller) stop() error {
	service.decided = true
	mount := service.mounted
	service.mounted = nil
	if mount == nil {
		return nil
	}
	return service.release(mount)
}
