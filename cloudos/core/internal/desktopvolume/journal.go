package desktopvolume

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
)

const (
	journalSectorSize = 512
	journalNoClient   = 0xffff
	journalCleanFlag  = 0x0002
	journalKnownFlags = 0x0001 | journalCleanFlag
)

var (
	errJournalRecoveryNeeded = errors.New("C: 的 NTFS 事务日志需要恢复。请在 Windows 内正常重启，不要在 VMware 中重置；若仍有提示，请由管理员检查")
	errJournalUnsupported    = errors.New("C: 的 NTFS 事务日志格式不支持")
	errJournalMalformed      = errors.New("无法核验 C: 的 NTFS 事务日志，请由管理员检查")
)

type journalVersion struct {
	major, minor int16
}

func (version journalVersion) String() string {
	return fmt.Sprintf("%d.%d", version.major, version.minor)
}

type journalHeader struct {
	version                            journalVersion
	logPageSize, usaOffset, areaOffset int
}

type journalLayout struct {
	fileSize                     uint64
	sequenceBits                 uint32
	recordHeaderSize, dataOffset int
}

type journalAreaGeometry struct {
	length, clientOffset int
}

type journalRestart struct {
	layout journalLayout
	area   []byte
	lsn    uint64
	clean  bool
}

func cleanLog(data []byte) bool {
	return classifyJournal(data) == nil
}

func classifyJournal(data []byte) error {
	if len(data) < 64<<10 {
		return fmt.Errorf("%w：日志数据不完整", errJournalMalformed)
	}
	if allBytes(data, 0xff) {
		return nil
	}
	pageSize := uint64(binary.LittleEndian.Uint32(data[16:]))
	if pageSize < journalSectorSize || pageSize > 32<<10 || !powerOfTwo(pageSize) {
		return fmt.Errorf("%w：重启页大小无效", errJournalMalformed)
	}
	pages := [2][]byte{data[:pageSize], data[pageSize : 2*pageSize]}
	var headers [2]journalHeader
	for index, page := range pages {
		header, err := readJournalHeader(page)
		if err != nil {
			return fmt.Errorf("%w（第 %d 个重启页）", err, index+1)
		}
		headers[index] = header
	}
	if headers[0].version != headers[1].version {
		return fmt.Errorf("%w：两个重启页的版本不一致（%s 和 %s）", errJournalMalformed, headers[0].version, headers[1].version)
	}
	if headers[0] != headers[1] {
		return fmt.Errorf("%w：两个重启页的布局不一致", errJournalMalformed)
	}
	header := headers[0]
	switch header.version {
	case journalVersion{1, 1}:
	case journalVersion{2, 0}:
		return fmt.Errorf("%w（版本 %s；可能存在快速启动缓存，无法确认）。请在 Windows 内正常重启后重试；若仍有提示，请由管理员检查", errJournalUnsupported, header.version)
	default:
		return fmt.Errorf("%w（版本 %s），请由管理员检查", errJournalUnsupported, header.version)
	}

	var geometries [2]journalAreaGeometry
	for index, page := range pages {
		geometry, err := readJournalAreaGeometry(page, header.areaOffset)
		if err != nil {
			return fmt.Errorf("%w（第 %d 个重启页）", err, index+1)
		}
		geometries[index] = geometry
	}
	if geometries[0] != geometries[1] {
		return fmt.Errorf("%w：两个重启区的长度或客户端数组偏移不一致", errJournalMalformed)
	}
	var restarts [2]journalRestart
	for index, page := range pages {
		restart, err := readJournalRestart(page, header, geometries[index])
		if err != nil {
			return fmt.Errorf("%w（第 %d 个重启页）", err, index+1)
		}
		restarts[index] = restart
	}
	first, second := restarts[0], restarts[1]
	if first.layout != second.layout || (first.lsn == second.lsn && !bytes.Equal(first.area, second.area)) {
		return fmt.Errorf("%w：两个重启区的内容不一致", errJournalMalformed)
	}
	latest := first
	if second.lsn > first.lsn {
		latest = second
	}
	if !latest.clean {
		return errJournalRecoveryNeeded
	}
	return nil
}

func readJournalHeader(page []byte) (journalHeader, error) {
	if string(page[:4]) != "RSTR" || binary.LittleEndian.Uint64(page[8:]) != 0 ||
		binary.LittleEndian.Uint32(page[16:]) != uint32(len(page)) {
		return journalHeader{}, fmt.Errorf("%w：重启页头无效", errJournalMalformed)
	}
	logPageSize := int(binary.LittleEndian.Uint32(page[20:]))
	usaOffset := int(binary.LittleEndian.Uint16(page[4:]))
	usaCount := int(binary.LittleEndian.Uint16(page[6:]))
	usaEnd := usaOffset + usaCount*2
	areaOffset := int(binary.LittleEndian.Uint16(page[24:]))
	if logPageSize < journalSectorSize || logPageSize > 64<<10 || !powerOfTwo(uint64(logPageSize)) ||
		usaCount != len(page)/journalSectorSize+1 || usaOffset < 30 || usaOffset%2 != 0 ||
		usaEnd > journalSectorSize-2 || areaOffset < usaEnd || areaOffset%8 != 0 || areaOffset >= len(page) {
		return journalHeader{}, fmt.Errorf("%w：重启页的更新序列数组或偏移无效", errJournalMalformed)
	}
	sequence := binary.LittleEndian.Uint16(page[usaOffset:])
	if sequence == 0 || sequence == 0xffff {
		return journalHeader{}, fmt.Errorf("%w：重启页的更新序列号无效", errJournalMalformed)
	}
	for tail := journalSectorSize - 2; tail < len(page); tail += journalSectorSize {
		if binary.LittleEndian.Uint16(page[tail:]) != sequence {
			return journalHeader{}, fmt.Errorf("%w：重启页扇区的更新序列不匹配", errJournalMalformed)
		}
	}
	return journalHeader{
		version: journalVersion{
			major: int16(binary.LittleEndian.Uint16(page[28:])),
			minor: int16(binary.LittleEndian.Uint16(page[26:])),
		},
		logPageSize: logPageSize, usaOffset: usaOffset, areaOffset: areaOffset,
	}, nil
}

func readJournalAreaGeometry(page []byte, areaOffset int) (journalAreaGeometry, error) {
	const baseAreaSize = 0x20
	if areaOffset+baseAreaSize > journalSectorSize-2 {
		return journalAreaGeometry{}, fmt.Errorf("%w：重启区头超出首个扇区", errJournalMalformed)
	}
	area := page[areaOffset:]
	length := int(binary.LittleEndian.Uint16(area[20:]))
	clientOffset := int(binary.LittleEndian.Uint16(area[22:]))
	if length > len(area) || clientOffset < baseAreaSize || clientOffset%8 != 0 ||
		clientOffset > length || areaOffset+clientOffset > journalSectorSize-2 {
		return journalAreaGeometry{}, fmt.Errorf("%w：重启区长度或客户端数组偏移无效", errJournalMalformed)
	}
	return journalAreaGeometry{length: length, clientOffset: clientOffset}, nil
}

func readJournalRestart(page []byte, header journalHeader, geometry journalAreaGeometry) (journalRestart, error) {
	const (
		legacyClientOffset = 0x30
		clientOffsetNTFS3  = 0x40
		clientSizeWindows  = 0xa0
		clientSizeNTFS3    = 0x60
	)
	area := page[header.areaOffset : header.areaOffset+geometry.length]
	length, clientOffset := geometry.length, geometry.clientOffset
	if clientOffset != legacyClientOffset && clientOffset != clientOffsetNTFS3 {
		return journalRestart{}, fmt.Errorf("%w（版本 %s，客户端数组偏移 %#x），请由管理员检查", errJournalUnsupported, header.version, clientOffset)
	}
	clients := binary.LittleEndian.Uint16(area[8:])
	free := binary.LittleEndian.Uint16(area[10:])
	inUse := binary.LittleEndian.Uint16(area[12:])
	closed := free == 0 && inUse == journalNoClient
	active := free == journalNoClient && inUse == 0
	if clients != 1 || (!closed && !active) {
		return journalRestart{}, fmt.Errorf("%w：重启区客户端列表无效", errJournalMalformed)
	}
	flags := binary.LittleEndian.Uint16(area[14:])
	if flags & ^uint16(journalKnownFlags) != 0 {
		return journalRestart{}, fmt.Errorf("%w（版本 %s，重启区标志 %#x），请由管理员检查", errJournalUnsupported, header.version, flags)
	}
	compact := clientOffset == clientOffsetNTFS3 && length == clientOffsetNTFS3+clientSizeNTFS3
	clientSize := clientSizeWindows
	if compact {
		clientSize = clientSizeNTFS3
	}
	if clientOffset+clientSize > length {
		return journalRestart{}, fmt.Errorf("%w：重启区中的客户端记录不完整", errJournalMalformed)
	}

	area = bytes.Clone(area)
	for tail := journalSectorSize - 2; tail < header.areaOffset+length; tail += journalSectorSize {
		fixup := header.usaOffset + 2*((tail+2)/journalSectorSize)
		copy(area[tail-header.areaOffset:], page[fixup:fixup+2])
	}
	client := area[clientOffset : clientOffset+clientSize]
	clearedClient := clientOffset == clientOffsetNTFS3 && closed && flags == journalCleanFlag && allBytes(client, 0)
	if compact && !clearedClient {
		return journalRestart{}, fmt.Errorf("%w（版本 %s，紧凑客户端记录未清空），请由管理员检查", errJournalUnsupported, header.version)
	}
	if !clearedClient && (binary.LittleEndian.Uint16(client[16:]) != journalNoClient ||
		binary.LittleEndian.Uint16(client[18:]) != journalNoClient || binary.LittleEndian.Uint32(client[28:]) != 8 ||
		string(client[32:40]) != "N\x00T\x00F\x00S\x00") {
		return journalRestart{}, fmt.Errorf("%w：重启区的 NTFS 客户端记录无效", errJournalMalformed)
	}
	layout := journalLayout{
		fileSize:         binary.LittleEndian.Uint64(area[24:]),
		sequenceBits:     binary.LittleEndian.Uint32(area[16:]),
		recordHeaderSize: int(binary.LittleEndian.Uint16(area[36:])),
		dataOffset:       int(binary.LittleEndian.Uint16(area[38:])),
	}
	minLogFileSize := uint64(2*len(page) + 48*header.logPageSize)
	sequenceBits := uint32(67 - bits.Len64(layout.fileSize))
	validSequenceBits := layout.sequenceBits == sequenceBits ||
		(clearedClient && powerOfTwo(layout.fileSize) && layout.sequenceBits == sequenceBits+1)
	minDataOffset := 0x28 + 2*(header.logPageSize/journalSectorSize+1)
	if layout.fileSize < minLogFileSize || layout.fileSize > 1<<32 || layout.fileSize%uint64(header.logPageSize) != 0 ||
		!validSequenceBits || layout.recordHeaderSize < 0x30 || layout.recordHeaderSize%8 != 0 ||
		layout.dataOffset < minDataOffset || layout.dataOffset%8 != 0 || layout.dataOffset+layout.recordHeaderSize > header.logPageSize {
		return journalRestart{}, fmt.Errorf("%w：重启区的日志文件几何信息无效", errJournalMalformed)
	}
	currentLSN := binary.LittleEndian.Uint64(area)
	if !layout.validLSN(currentLSN) {
		return journalRestart{}, fmt.Errorf("%w：重启区的当前日志序列号无效", errJournalMalformed)
	}
	if active {
		oldestLSN := binary.LittleEndian.Uint64(client)
		restartLSN := binary.LittleEndian.Uint64(client[8:])
		if oldestLSN > currentLSN || restartLSN > currentLSN || !layout.validLSN(oldestLSN) || !layout.validLSN(restartLSN) {
			return journalRestart{}, fmt.Errorf("%w：NTFS 客户端的日志序列号无效", errJournalMalformed)
		}
	}
	return journalRestart{
		layout: layout, area: area, lsn: currentLSN, clean: closed || flags&journalCleanFlag != 0,
	}, nil
}

func (layout journalLayout) validLSN(lsn uint64) bool {
	offset := (lsn << layout.sequenceBits) >> (layout.sequenceBits - 3)
	return lsn < 1<<63 && offset < layout.fileSize
}
