package datamount

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"clouddesktop/guestool/internal/vhdhandoff"
)

const (
	testCache     = "7da5c943-777c-4d8e-bcf8-f2a570e4f912"
	testPartition = "a1a8222f-f5fa-4a38-80d1-c7fed0b5b471"
	testSID       = "S-1-5-21-100-200-300-1001"
	testDevice    = `\\.\PhysicalDrive9`
	testVolume    = `\\?\Volume{4dd773de-3e49-43ad-a9bf-c55d36789842}\`
)

func TestNoSelectionNeverOpensDataDisk(t *testing.T) {
	native := newMockBackend()
	owner := native.active
	native.active = session{}
	native.absent = true
	service := controller{native: native, cachePARTUUID: testCache}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.active = owner
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.absent = false
	native.active = session{}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	owner.revision++
	owner.authID++
	native.active = owner
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.expect(t, "session", "session", "handoff")
}

func TestHandoffAfterPreLoginAndRejectedConsole(t *testing.T) {
	const success = "session,handoff,session,consume,close claim,session,drive free,open,attach,device,resolve,session,drive free,map,verify map,session"
	for _, test := range []struct {
		name, claimSID    string
		loginDelay        time.Duration
		wrongKey          bool
		wantError, events string
	}{
		{"valid claim", testSID, time.Minute, false, "", success},
		{"expired before eligible login", testSID, 2 * time.Minute, false, "expired or out-of-window", "session,handoff"},
		{"bad MAC", testSID, time.Minute, true, "authentication failed", "session,handoff"},
		{"wrong SID", "S-1-5-21-100-200-300-1002", time.Minute, false, "does not match", "session,handoff,close claim"},
	} {
		t.Run(test.name, func(t *testing.T) {
			published := time.Unix(1800000000, 0)
			mock := newMockBackend()
			owner := mock.active
			key := bytes.Repeat([]byte{47}, 32)
			packet, err := vhdhandoff.Encode(vhdhandoff.Claim{
				CachePARTUUID: testCache, OwnerID: mock.claim.ownerID, WindowsSID: test.claimSID,
				DiskID: mock.claim.diskID, DataPARTUUID: testPartition,
				Nonce: "e37baa3afb5d516d8dc5b6428e571300", ExpiresUnix: published.Add(2 * time.Minute).Unix(),
			}, key, published)
			if err != nil {
				t.Fatal(err)
			}
			if test.wrongKey {
				key = bytes.Repeat([]byte{48}, 32)
			}
			native := &timedHandoffBackend{mockBackend: mock, key: key, packet: packet, now: published}
			service := controller{native: native, cachePARTUUID: testCache}
			mock.active = session{}
			if err := service.tick(); err != nil {
				t.Fatal(err)
			}
			mock.expect(t, "session")
			mock.active = session{id: owner.id, sid: owner.sid, authID: owner.authID - 1, revision: 1}
			mock.failure = "session"
			if err := service.tick(); err == nil {
				t.Fatal("ineligible console token was accepted")
			}
			mock.expect(t, "session", "session")
			mock.events, mock.failure = nil, ""
			owner.revision = 2
			mock.active = owner
			native.now = published.Add(test.loginDelay)
			err = service.tick()
			if test.wantError == "" && err != nil || test.wantError != "" && (err == nil || !strings.Contains(err.Error(), test.wantError)) {
				t.Fatalf("login returned %v; wanted error %q", err, test.wantError)
			}
			mock.expect(t, strings.Split(test.events, ",")...)
		})
	}
}

func TestP4NotReadyDoesNotDecideTheBoot(t *testing.T) {
	native := newMockBackend()
	native.waiting = true
	service := controller{native: native, cachePARTUUID: testCache}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.expect(t, "session", "handoff")
	native.waiting, native.absent = false, true
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.expect(t, "session", "handoff", "session", "handoff")
}

func TestUnsafeSelectionDoesNotConsumeOrOpenDisk(t *testing.T) {
	for _, test := range []struct {
		name   string
		setup  func(*mockBackend)
		events []string
	}{
		{"no active session", func(native *mockBackend) { native.active = session{} }, []string{"session"}},
		{"ambiguous session", func(native *mockBackend) { native.failure = "session" }, []string{"session"}},
		{"bad or expired handoff", func(native *mockBackend) { native.failure = "handoff" }, []string{"session", "handoff"}},
		{"wrong owner SID", func(native *mockBackend) { native.claim.windowsSID = "S-1-5-21-100-200-300-1002" }, []string{"session", "handoff", "close claim"}},
		{"wrong cache", func(native *mockBackend) { native.claim.cachePARTUUID = testPartition }, []string{"session", "handoff", "close claim"}},
		{"session replaced before claim", func(native *mockBackend) { native.replaceAt = 2 }, []string{"session", "handoff", "session", "close claim"}},
		{"claim could not be consumed", func(native *mockBackend) { native.failure = "consume" }, []string{"session", "handoff", "session", "consume", "close claim"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			native := newMockBackend()
			test.setup(native)
			service := controller{native: native, cachePARTUUID: testCache}
			err := service.tick()
			if (err != nil) != (test.name != "no active session") {
				t.Fatalf("unexpected result: %v", err)
			}
			native.expect(t, test.events...)
		})
	}
}

func TestConsumedClaimDoesNotRetryUnsafeDisk(t *testing.T) {
	const prefix = "session,handoff,session,consume,close claim,session,drive free"
	for _, test := range []struct {
		name   string
		events string
	}{
		{"drive free", prefix},
		{"open", prefix + ",open"},
		{"attach", prefix + ",open,attach,close disk"},
		{"device", prefix + ",open,attach,device,detach,close disk"},
		{"resolve", prefix + ",open,attach,device,resolve,detach,close disk"},
		{"map", prefix + ",open,attach,device,resolve,session,drive free,map,detach,close disk"},
		{"verify map", prefix + ",open,attach,device,resolve,session,drive free,map,verify map,unmap,detach,close disk"},
	} {
		t.Run(test.name, func(t *testing.T) {
			native := newMockBackend()
			native.failure = test.name
			service := controller{native: native, cachePARTUUID: testCache}
			if err := service.tick(); err == nil {
				t.Fatal("operation failure ignored")
			}
			if err := service.tick(); err != nil {
				t.Fatal(err)
			}
			if actual := strings.Join(native.events, ","); actual != test.events {
				t.Fatalf("events %q, want %q", actual, test.events)
			}
		})
	}
}

func TestMapsOnlyVerifiedVolumeThenDetachesOnLogonChange(t *testing.T) {
	native := newMockBackend()
	service := controller{native: native, cachePARTUUID: testCache}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.active.authID++
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.expect(t, "session", "handoff", "session", "consume", "close claim", "session", "drive free", "open", "attach", "device", "resolve", "session", "drive free", "map", "verify map", "session", "session", "verify map", "session", "unmap", "detach", "close disk")
}

func TestSessionChangeImmediatelyAfterClaimNeverOpensDisk(t *testing.T) {
	native := newMockBackend()
	native.replaceAt = 3
	service := controller{native: native, cachePARTUUID: testCache}
	if err := service.tick(); err == nil {
		t.Fatal("session replacement ignored")
	}
	native.expect(t, "session", "handoff", "session", "consume", "close claim", "session")
}

func TestSessionChangeBetweenAttachAndMapNeverExposesDrive(t *testing.T) {
	native := newMockBackend()
	native.replaceAt = 4
	service := controller{native: native, cachePARTUUID: testCache}
	if err := service.tick(); err == nil {
		t.Fatal("session replacement ignored")
	}
	native.expect(t, "session", "handoff", "session", "consume", "close claim", "session", "drive free", "open", "attach", "device", "resolve", "session", "detach", "close disk")
}

func TestCleanupClosesNonPermanentAttachmentEvenOnError(t *testing.T) {
	native := newMockBackend()
	service := controller{native: native, cachePARTUUID: testCache}
	if err := service.tick(); err != nil {
		t.Fatal(err)
	}
	native.events = nil
	native.failure = "detach"
	if err := service.stop(); err == nil {
		t.Fatal("detach failure ignored")
	}
	native.expect(t, "unmap", "detach", "close disk")
}

type mockBackend struct {
	events    []string
	active    session
	claim     selection
	absent    bool
	waiting   bool
	failure   string
	replaceAt int
	queries   int
}

func newMockBackend() *mockBackend {
	return &mockBackend{
		active: session{id: 6, sid: testSID, authID: 100},
		claim: selection{
			windowsSID: testSID, cachePARTUUID: testCache, dataPARTUUID: testPartition,
			ownerID: "student", diskID: "8aee5570-2abd-40a9-92de-c7ece1eafb3d",
		},
	}
}

func (mock *mockBackend) note(event string) error {
	mock.events = append(mock.events, event)
	if mock.failure == event {
		return errors.New("mock " + event + " failure")
	}
	return nil
}

func (mock *mockBackend) expect(t *testing.T, events ...string) {
	t.Helper()
	if !slices.Equal(mock.events, events) {
		t.Fatalf("events %v, want %v", mock.events, events)
	}
}

func (mock *mockBackend) activeSession() (session, error) {
	mock.queries++
	if mock.queries == mock.replaceAt {
		mock.active.authID++
	}
	return mock.active, mock.note("session")
}

func (mock *mockBackend) readHandoff() (pendingClaim, error) {
	if err := mock.note("handoff"); err != nil || mock.absent {
		return nil, err
	}
	if mock.waiting {
		return nil, errHandoffNotReady
	}
	return mockClaim{mock}, nil
}

func (mock *mockBackend) driveFree(active session) error {
	if active != mock.active {
		return errors.New("checked D: under wrong session")
	}
	return mock.note("drive free")
}

func (mock *mockBackend) openDisk(diskSelection selection) (virtualDisk, error) {
	if diskSelection != mock.claim {
		return nil, errors.New("wrong disk selection")
	}
	if err := mock.note("open"); err != nil {
		return nil, err
	}
	return mockDisk{mock}, nil
}

func (mock *mockBackend) resolveVolume(device, partition, sid string) (string, error) {
	if device != testDevice || partition != testPartition || sid != testSID {
		return "", errors.New("wrong device, partition or SID")
	}
	return testVolume, mock.note("resolve")
}

func (mock *mockBackend) mapDrive(volume string) error {
	if volume != testVolume {
		return errors.New("mapped wrong volume")
	}
	return mock.note("map")
}

func (mock *mockBackend) verifyDrive(active session, volume string) error {
	if active != mock.active || volume != testVolume {
		return errors.New("verified wrong mapping or session")
	}
	return mock.note("verify map")
}

func (mock *mockBackend) unmapDrive(volume string) error {
	if volume != testVolume {
		return errors.New("unmapped wrong volume")
	}
	return mock.note("unmap")
}

type mockClaim struct{ native *mockBackend }

func (claim mockClaim) selected() selection { return claim.native.claim }
func (claim mockClaim) consume() error      { return claim.native.note("consume") }
func (claim mockClaim) close() error        { return claim.native.note("close claim") }

type timedHandoffBackend struct {
	*mockBackend
	key, packet []byte
	now         time.Time
}

func (native *timedHandoffBackend) readHandoff() (pendingClaim, error) {
	if err := native.note("handoff"); err != nil {
		return nil, err
	}
	claim, err := vhdhandoff.Decode(native.packet, native.key, native.now)
	if err != nil {
		return nil, err
	}
	native.claim = selection{cachePARTUUID: claim.CachePARTUUID, ownerID: claim.OwnerID, windowsSID: claim.WindowsSID,
		diskID: claim.DiskID, dataPARTUUID: claim.DataPARTUUID}
	return mockClaim{native.mockBackend}, nil
}

type mockDisk struct{ native *mockBackend }

func (disk mockDisk) attach() error { return disk.native.note("attach") }
func (disk mockDisk) attachedDevice() (string, error) {
	return testDevice, disk.native.note("device")
}
func (disk mockDisk) detach() error { return disk.native.note("detach") }
func (disk mockDisk) close() error  { return disk.native.note("close disk") }
