package factorynative

import (
	"bytes"
	"errors"
	"fmt"
	"math/bits"
	"strconv"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	cacheLabel         = "WINCACHE"
	logPrefixBytes     = 64 << 10
	logMaxBytes        = 256 << 20
	outerQuickLogBytes = 64 << 20
	quickLogBytes      = 8 << 20
)

var (
	ErrCacheRecoverable     = errors.New("WINCACHE needs one Windows boot to replay its NTFS journal")
	errJournalVersion       = errors.New("unsupported NTFS journal 2.0 (2.0 can retain Windows cached metadata)")
	errJournalNeedsRecovery = errors.New("latest NTFS transaction log restart needs recovery; fully shut down Windows")
)

func IsRecoverableCacheMessage(message string) bool {
	return strings.Contains(message, ErrCacheRecoverable.Error())
}

func recoverableCacheError(identity ntfsIdentity, err error) error {
	if identity.label == cacheLabel && err != nil {
		return fmt.Errorf("%w: %w", ErrCacheRecoverable, err)
	}
	return err
}

func checkJournalReadBudget(prefix []byte, size, budget uint64) error {
	if size > budget && allBytes(prefix, 0xff) {
		return maintenanceError(errors.New("all-FF NTFS $LogFile exceeds the quick verification budget; a prefix does not prove it is empty"))
	}
	return nil
}

type ntfsIdentity struct {
	label           string
	disk, partition vhdx.GUID
}

type ntfsReader struct {
	probe   func() error
	info    func() ([]byte, error)
	list    func() ([]byte, error)
	hiber   func(string) ([]byte, error)
	journal func() (journalRead, error)
}

type journalRead struct {
	prefix []byte
	size   uint64
	allFF  bool
}

func sameInnerNTFS(parent, active []byte, sector, sectors uint64) error {
	for _, boot := range [][]byte{parent, active} {
		if len(boot) < 512 || string(boot[3:11]) != "NTFS    " || uint64(le.Uint16(boot[11:])) != sector || le.Uint16(boot[510:]) != 0xaa55 ||
			le.Uint64(boot[40:]) == 0 || le.Uint64(boot[40:]) > sectors || le.Uint64(boot[72:]) == 0 {
			return errors.New("invalid NTFS boot sector identity in the effective Windows VHDX")
		}
	}
	if le.Uint64(parent[72:]) != le.Uint64(active[72:]) || le.Uint64(parent[40:]) != le.Uint64(active[40:]) {
		return errors.New("effective Windows NTFS volume identity differs from the sealed base")
	}
	return nil
}

func verifyNTFS(registered profile, identity ntfsIdentity, source ntfsReader) (uint16, error) {
	if err := source.probe(); err != nil {
		return 0, fmt.Errorf("ntfs-3g.probe --readonly refused %s: %w", identity.label, err)
	}
	info, err := source.info()
	if err != nil {
		return 0, fmt.Errorf("cannot read %s NTFS volume metadata: %w", identity.label, err)
	}
	flagsText, err := ntfsField(info, "Volume Flags:")
	values := strings.Fields(flagsText)
	if err != nil || len(values) == 0 || len(values[0]) != 6 || !strings.HasPrefix(values[0], "0x") {
		return 0, errors.New("cannot establish exact NTFS volume flags")
	}
	flags, err := strconv.ParseUint(values[0][2:], 16, 16)
	if err != nil {
		return 0, errors.New("invalid NTFS volume flags")
	}
	if flags&1 != 0 {
		return 0, recoverableCacheError(identity, fmt.Errorf("%s is dirty (flags %#04x); fully shut down Windows and investigate", identity.label, flags))
	}
	version, err := ntfsField(info, "Volume Version:")
	if err != nil || version != "3.1" {
		return 0, fmt.Errorf("cannot establish NTFS 3.1 on %s (reported %q)", identity.label, version)
	}
	boundOuter := identity.label == cacheLabel && !identity.disk.IsZero() && !identity.partition.IsZero() &&
		identity.disk == registered.disk && identity.partition == registered.cache
	if len(values) != 1 || flags != 0 && !(flags == 0x0080 && boundOuter) {
		return 0, fmt.Errorf("%s has unsupported NTFS flags %#04x", identity.label, flags)
	}
	entries, err := source.list()
	if err != nil {
		return 0, fmt.Errorf("cannot inspect %s NTFS root for hibernation: %w", identity.label, err)
	}
	var hiberfile string
	for _, name := range strings.Split(string(entries), "\n") {
		if strings.EqualFold(name, "hiberfil.sys") {
			if hiberfile != "" {
				return 0, errors.New("ambiguous hibernation file name")
			}
			hiberfile = name
		}
	}
	if hiberfile != "" {
		header, err := source.hiber(hiberfile)
		if err != nil || len(header) != 4096 || !allBytes(header, 0) {
			return 0, fmt.Errorf("%s NTFS hibernation header is active, incomplete or unknown: %v", identity.label, err)
		}
	}
	journal, err := source.journal()
	if err == nil {
		err = checkJournal(journal)
	}
	if err != nil {
		err = fmt.Errorf("%s $LogFile: %w", identity.label, err)
		if errors.Is(err, errJournalVersion) || errors.Is(err, errJournalNeedsRecovery) {
			err = recoverableCacheError(identity, err)
		}
		return 0, err
	}
	return uint16(flags), nil
}

func ntfsField(data []byte, field string) (string, error) {
	var result string
	var count int
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), field); ok {
			result = strings.TrimSpace(value)
			count++
		}
	}
	if count != 1 || result == "" {
		return "", fmt.Errorf("could not read a unique %s", field)
	}
	return result, nil
}

func checkJournal(evidence journalRead) error {
	data := evidence.prefix
	if len(data) != logPrefixBytes || evidence.size < logPrefixBytes || evidence.size > logMaxBytes {
		return errors.New("incomplete or out-of-policy NTFS journal")
	}
	if allBytes(data, 0xff) {
		if evidence.allFF {
			return nil
		}
		return errors.New("all-FF prefix is not proof of an empty NTFS journal")
	}
	pageSize := int(le.Uint32(data[16:]))
	if !powerOfTwo(pageSize) || pageSize < 512 || pageSize > len(data)/2 {
		return errors.New("invalid NTFS restart page size")
	}
	first, err := parseRestart(data[:pageSize], evidence.size)
	if err != nil {
		return fmt.Errorf("first restart page: %w", err)
	}
	second, err := parseRestart(data[pageSize:2*pageSize], evidence.size)
	if err != nil {
		return fmt.Errorf("second restart page: %w", err)
	}
	if first.layout != second.layout || first.lsn == second.lsn && !bytes.Equal(first.area, second.area) {
		return errors.New("conflicting NTFS restart pages")
	}
	latest := first
	if second.lsn > first.lsn {
		latest = second
	}
	if !latest.clean {
		return errJournalNeedsRecovery
	}
	return nil
}

type restartLayout struct {
	usa, areaOffset, areaLength, clientOffset, logPage int
	headerLength, dataOffset, lsnBits                  int
	fileSize                                           uint64
}

type restartPage struct {
	area   []byte
	layout restartLayout
	lsn    uint64
	clean  bool
}

func parseRestart(data []byte, journalBytes uint64) (restartPage, error) {
	const block, clientSize, noClient = 512, 160, 0xffff
	var result restartPage
	invalid := errors.New("malformed NTFS 1.1 restart page")
	if string(data[:4]) != "RSTR" || le.Uint64(data[8:]) != 0 || le.Uint32(data[16:]) != uint32(len(data)) {
		return result, invalid
	}
	major, minor := le.Uint16(data[28:]), le.Uint16(data[26:])
	if major == 2 && minor == 0 {
		return result, errJournalVersion
	}
	if major != 1 || minor != 1 {
		return result, fmt.Errorf("unsupported NTFS journal %d.%d (2.0 can retain Windows cached metadata)", major, minor)
	}
	layout := restartLayout{
		usa: int(le.Uint16(data[4:])), areaOffset: int(le.Uint16(data[24:])), logPage: int(le.Uint32(data[20:])),
	}
	usaCount := int(le.Uint16(data[6:]))
	if layout.usa < 30 || layout.usa%2 != 0 || usaCount != 1+len(data)/block || layout.usa+2*usaCount > block-2 ||
		layout.areaOffset < layout.usa+2*usaCount || layout.areaOffset%8 != 0 || layout.areaOffset+48 > block-2 ||
		!powerOfTwo(layout.logPage) || layout.logPage < block || layout.logPage > logPrefixBytes {
		return result, invalid
	}
	page := bytes.Clone(data)
	sequence := le.Uint16(page[layout.usa:])
	if sequence == 0 || sequence == noClient {
		return result, invalid
	}
	for index := 1; index < usaCount; index++ {
		tail, fixup := index*block-2, layout.usa+index*2
		if le.Uint16(page[tail:]) != sequence {
			return result, errors.New("torn NTFS restart page (update sequence mismatch)")
		}
		copy(page[tail:tail+2], page[fixup:fixup+2])
	}
	area := page[layout.areaOffset:]
	layout.areaLength, layout.clientOffset = int(le.Uint16(area[20:])), int(le.Uint16(area[22:]))
	layout.fileSize, layout.lsnBits = le.Uint64(area[24:]), int(le.Uint32(area[16:]))
	layout.headerLength, layout.dataOffset = int(le.Uint16(area[36:])), int(le.Uint16(area[38:]))
	if layout.areaLength > len(area) || layout.clientOffset < 48 || layout.clientOffset%8 != 0 || layout.areaOffset+layout.clientOffset > block-2 ||
		layout.clientOffset+clientSize > layout.areaLength || layout.fileSize > journalBytes || journalBytes-layout.fileSize >= uint64(layout.logPage) ||
		layout.fileSize < uint64(2*len(page)+48*layout.logPage) || layout.fileSize%uint64(layout.logPage) != 0 ||
		layout.lsnBits != 67-bits.Len64(layout.fileSize) || layout.headerLength < 48 || layout.headerLength%8 != 0 ||
		layout.dataOffset < 40+2*(layout.logPage/block+1) || layout.dataOffset%8 != 0 || layout.dataOffset+layout.headerLength > layout.logPage {
		return result, invalid
	}
	clients, free, inUse, flags := le.Uint16(area[8:]), le.Uint16(area[10:]), le.Uint16(area[12:]), le.Uint16(area[14:])
	closed := free == 0 && inUse == noClient
	if clients != 1 || !(closed || free == noClient && inUse == 0) || flags&^uint16(3) != 0 {
		return result, invalid
	}
	client := area[layout.clientOffset:]
	if le.Uint16(client[16:]) != noClient || le.Uint16(client[18:]) != noClient || le.Uint32(client[28:]) != 8 || string(client[32:40]) != "N\x00T\x00F\x00S\x00" {
		return result, invalid
	}
	current := le.Uint64(area)
	validLSN := func(lsn uint64) bool {
		return lsn < 1<<63 && (lsn<<layout.lsnBits)>>(layout.lsnBits-3) < layout.fileSize
	}
	if !validLSN(current) {
		return result, invalid
	}
	if !closed {
		oldest, restart := le.Uint64(client), le.Uint64(client[8:])
		if oldest > current || restart > current || !validLSN(oldest) || !validLSN(restart) {
			return result, invalid
		}
	}
	return restartPage{area[:layout.areaLength], layout, current, closed || flags&2 != 0}, nil
}

func powerOfTwo(value int) bool {
	return value > 0 && value&(value-1) == 0
}
