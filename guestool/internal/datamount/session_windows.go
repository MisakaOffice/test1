package datamount

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"clouddesktop/guestool/internal/vhdhandoff"
)

var (
	wtsAPI            = systemDLL("wtsapi32.dll")
	activeConsoleProc = kernel32.NewProc("WTSGetActiveConsoleSessionId")
	wtsEnumerate      = wtsAPI("WTSEnumerateSessionsW")
	wtsQueryInfo      = wtsAPI("WTSQuerySessionInformationW")
	wtsFree           = wtsAPI("WTSFreeMemory")
	wtsUserToken      = wtsAPI("WTSQueryUserToken")
	impersonateProc   = advapi32.NewProc("ImpersonateLoggedOnUser")
	revertProc        = advapi32.NewProc("RevertToSelf")
)

type wtsSessionInfo struct {
	id      uint32
	station *uint16
	state   uint32
}

func consoleSession() (uint32, error) {
	console, _, _ := activeConsoleProc.Call()
	enumerate, err := wtsEnumerate.address()
	if err != nil {
		return 0, err
	}
	free, err := wtsFree.address()
	if err != nil {
		return 0, err
	}
	var entries *wtsSessionInfo
	var count uint32
	ok, _, callErr := syscall.SyscallN(enumerate, 0, 0, 1, uintptr(unsafe.Pointer(&entries)), uintptr(unsafe.Pointer(&count)))
	if ok == 0 {
		return 0, winError("WTSEnumerateSessionsW", callErr)
	}
	defer syscall.SyscallN(free, uintptr(unsafe.Pointer(entries)))
	if count > 4096 || (count != 0 && entries == nil) {
		return 0, errors.New("invalid WTS session list")
	}
	rows := make([]interactiveSession, 0, count)
	for _, entry := range unsafe.Slice(entries, count) {
		if entry.id == 0 || entry.state == wtsListen || entry.id == ^uint32(0) {
			continue
		}
		name, err := wtsSessionInfoBytes(entry.id, 5)
		if err != nil || len(name) < 2 || len(name)%2 != 0 {
			return 0, fmt.Errorf("cannot determine whether WTS session %d is signed in: %w", entry.id, errors.Join(err, errors.New("invalid WTS user information")))
		}
		rows = append(rows, interactiveSession{id: entry.id, state: entry.state, signedIn: name[0] != 0 || name[1] != 0})
	}
	id, err := selectInteractive(uint32(console), rows)
	if err != nil || id == 0 {
		return id, err
	}
	protocol, err := wtsSessionInfoBytes(id, 16)
	if err != nil || len(protocol) != 2 || protocol[0] != 0 || protocol[1] != 0 {
		return 0, errors.New("WTS session is not the local hardware console")
	}
	state, err := wtsSessionInfoBytes(id, 25)
	if err != nil || !unlockedConsole(id, state) {
		return 0, errors.New("console session is locked or its state cannot be determined")
	}
	return id, nil
}

func wtsSessionInfoBytes(id uint32, class uintptr) ([]byte, error) {
	query, err := wtsQueryInfo.address()
	if err != nil {
		return nil, err
	}
	free, err := wtsFree.address()
	if err != nil {
		return nil, err
	}
	var data *byte
	var size uint32
	ok, _, callErr := syscall.SyscallN(query, 0, uintptr(id), class, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&size)))
	if ok == 0 {
		return nil, winError("WTSQuerySessionInformationW", callErr)
	}
	defer syscall.SyscallN(free, uintptr(unsafe.Pointer(data)))
	if size > 4096 || (size != 0 && data == nil) {
		return nil, errors.New("invalid WTS information size")
	}
	return append([]byte(nil), unsafe.Slice(data, size)...), nil
}

func userToken(id uint32) (syscall.Token, error) {
	address, err := wtsUserToken.address()
	if err != nil {
		return 0, err
	}
	var token syscall.Token
	ok, _, callErr := syscall.SyscallN(address, uintptr(id), uintptr(unsafe.Pointer(&token)))
	if ok == 0 {
		return 0, winError("WTSQueryUserToken", callErr)
	}
	return token, nil
}

func tokenIdentity(token syscall.Token) (session, error) {
	var identity session
	var size uint32
	if err := syscall.GetTokenInformation(token, syscall.TokenSessionId, (*byte)(unsafe.Pointer(&identity.id)), 4, &size); err != nil || size != 4 {
		return session{}, errors.Join(err, errors.New("cannot establish access token session ID"))
	}
	var statistics [7]uint64
	if err := syscall.GetTokenInformation(token, syscall.TokenStatistics, (*byte)(unsafe.Pointer(&statistics[0])), uint32(unsafe.Sizeof(statistics)), &size); err != nil || size != uint32(unsafe.Sizeof(statistics)) {
		return session{}, errors.Join(err, errors.New("cannot establish access token authentication ID"))
	}
	identity.authID = statistics[1]
	user, err := token.GetTokenUser()
	if err != nil {
		return session{}, err
	}
	identity.sid, err = user.User.Sid.String()
	return identity, err
}

func (native *windowsBackend) activeSession() (session, error) {
	revision := native.revision.Load()
	id, err := consoleSession()
	if err != nil || id == 0 {
		return session{}, err
	}
	token, err := userToken(id)
	if err != nil {
		return session{}, err
	}
	defer token.Close()
	identity, err := tokenIdentity(token)
	if err != nil || identity.id != id || !vhdhandoff.ValidSID(identity.sid) || identity.authID == 0 {
		return session{}, errors.Join(err, errors.New("unsupported or mismatched Windows user token"))
	}
	var elevationType, size uint32
	if err := syscall.GetTokenInformation(token, syscall.TokenElevationType, (*byte)(unsafe.Pointer(&elevationType)), 4, &size); err != nil || size != 4 || elevationType != 1 {
		return session{}, errors.New("cannot prove the active user has a single, unsplit DOS device namespace")
	}
	user, err := token.GetTokenUser()
	if err != nil {
		return session{}, err
	}
	_, domain, kind, err := user.User.Sid.LookupAccount("")
	var computer [256]uint16
	length := uint32(len(computer))
	if err != nil || syscall.GetComputerName(&computer[0], &length) != nil || kind != 1 ||
		!strings.EqualFold(domain, syscall.UTF16ToString(computer[:])) {
		return session{}, errors.New("active SID does not resolve to a local Windows user")
	}
	if revision != native.revision.Load() {
		return session{}, errors.New("WTS session changed during identity check")
	}
	identity.revision = revision
	return identity, nil
}

func asSessionUser(want session, action func() error) (err error) {
	token, err := userToken(want.id)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, token.Close()) }()
	actual, err := tokenIdentity(token)
	actual.revision = want.revision
	if err != nil || actual != want {
		return errors.Join(err, errors.New("WTS access token changed"))
	}
	runtime.LockOSThread()
	unlock := true
	defer func() {
		if unlock {
			runtime.UnlockOSThread()
		}
	}()
	ok, _, callErr := impersonateProc.Call(uintptr(token))
	if ok == 0 {
		return winError("ImpersonateLoggedOnUser", callErr)
	}
	defer func() {
		ok, _, callErr := revertProc.Call()
		if ok == 0 {
			unlock = false
			process, _ := syscall.GetCurrentProcess()
			_ = syscall.TerminateProcess(process, 1)
			panic(winError("RevertToSelf", callErr))
		}
	}()
	return action()
}
