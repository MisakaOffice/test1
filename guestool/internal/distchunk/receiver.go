package distchunk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

var candidateNames = [2]string{"base.vhdx", "version-1.vhdx"}

type Progress struct {
	TotalBytes    int64
	VerifiedBytes int64
	DownloadBytes int64
	ReusedBytes   int64
	ZeroBytes     int64
	SealedBytes   int64
	ResumedBytes  int64
	Verified      bool
}

type placementKind byte

const (
	pending placementKind = iota
	fromNetwork
	fromReuse
	fromZero
	fromResume
)

type placement struct {
	chunk   Chunk
	section int
	ordinal int
	kind    placementKind
}

type blockGroup struct {
	chunk  Chunk
	staged []*placement
	sealed []sourceChunk
}

type Receiver struct {
	op       sync.Mutex
	mu       sync.RWMutex
	dir      string
	plan     ReceivePlan
	root     Hash
	journal  *os.File
	files    [2]*os.File
	bits     []byte
	ordered  []*blockGroup
	groups   map[Hash]*blockGroup
	staged   [2][]*placement
	progress Progress
	closed   bool
}

func OpenReceiver(dir string, manifest Manifest, trustedRoot Hash, sealed ...SealedSection) (*Receiver, error) {
	return OpenReceiverContext(context.Background(), dir, manifest, trustedRoot, sealed...)
}

func OpenReceiverContext(ctx context.Context, dir string, manifest Manifest, trustedRoot Hash, sealed ...SealedSection) (*Receiver, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plan, err := PlanReceive(manifest, trustedRoot, sealed...)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, errors.New("empty chunk staging directory")
	}
	path, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	receiver := &Receiver{dir: path, plan: plan, root: trustedRoot, groups: make(map[Hash]*blockGroup)}
	if err := receiver.open(ctx, root, directory); err != nil {
		return nil, errors.Join(err, receiver.Close())
	}
	return receiver, nil
}

func (receiver *Receiver) open(ctx context.Context, root *os.Root, directory *os.File) error {
	journal, err := openRegular(root, journalName, os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	receiver.journal = journal
	if err := lockJournal(journal); err != nil {
		return err
	}
	info, err := journal.Stat()
	if err != nil {
		return err
	}
	fresh := info.Size() == 0
	if fresh {
		for _, name := range candidateNames {
			if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
				return errors.Join(ErrResumeMismatch, err)
			}
		}
	}
	bits, scanAll, err := prepareJournal(journal, receiver.root, receiver.plan, fresh)
	if err != nil {
		return err
	}
	receiver.bits = bits
	ordinal := 0
	for index, section := range receiver.plan.manifest.Sections {
		receiver.progress.TotalBytes += section.Size
		sealed := receiver.plan.sealed[index]
		if sealed.Reader != nil {
			receiver.progress.VerifiedBytes += section.Size
			receiver.progress.SealedBytes += section.Size
		} else {
			file, err := openRegular(root, candidateNames[index], os.O_RDWR|os.O_CREATE)
			if err != nil {
				return err
			}
			receiver.files[index] = file
			if err := receiver.recoverSection(ctx, file, section, ordinal, scanAll); err != nil {
				return err
			}
		}
		for _, chunk := range section.Chunks {
			group := receiver.groups[chunk.Hash]
			if group == nil {
				group = &blockGroup{chunk: chunk}
				receiver.groups[chunk.Hash] = group
				receiver.ordered = append(receiver.ordered, group)
			}
			if sealed.Reader != nil {
				group.sealed = append(group.sealed, sourceChunk{chunk: chunk, reader: sealed.Reader})
				continue
			}
			entry := &placement{chunk: chunk, section: index, ordinal: ordinal}
			if bitSet(receiver.bits, ordinal) {
				entry.kind = fromResume
				receiver.progress.VerifiedBytes += chunk.Length
				receiver.progress.ResumedBytes += chunk.Length
			}
			ordinal++
			group.staged = append(group.staged, entry)
			receiver.staged[index] = append(receiver.staged[index], entry)
		}
	}
	if err := journal.Truncate(receiver.plan.JournalBytes); err != nil {
		return err
	}
	if len(bits) != 0 {
		if _, err := journal.WriteAt(bits, journalHeaderSize); err != nil {
			return err
		}
	}
	if err := journal.Sync(); err != nil {
		return err
	}
	return errors.Join(ctx.Err(), syncDirectory(directory))
}

func (receiver *Receiver) recoverSection(ctx context.Context, file *os.File, section Section, ordinal int, scanAll bool) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	for _, chunk := range section.Chunks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if scanAll || bitSet(receiver.bits, ordinal) {
			good := false
			if chunk.Offset+chunk.Length <= info.Size() {
				_, err := readBlock(ctx, io.NewSectionReader(file, chunk.Offset, chunk.Length), chunk.Block)
				if err != nil && !errors.Is(err, ErrIntegrity) {
					return err
				}
				good = err == nil
			}
			markBit(receiver.bits, ordinal, good)
		}
		ordinal++
	}
	if info.Size() < section.Size {
		var zeros [1 << 20]byte
		for offset := info.Size(); offset < section.Size; {
			if err := ctx.Err(); err != nil {
				return err
			}
			amount := min(section.Size-offset, int64(len(zeros)))
			n, err := file.WriteAt(zeros[:amount], offset)
			if err != nil || int64(n) != amount {
				return errors.Join(io.ErrShortWrite, err)
			}
			offset += amount
		}
	} else if info.Size() > section.Size {
		if err := file.Truncate(section.Size); err != nil {
			return err
		}
	}
	return file.Sync()
}

func (receiver *Receiver) Close() error {
	receiver.op.Lock()
	defer receiver.op.Unlock()
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if receiver.closed {
		return nil
	}
	receiver.closed = true
	var err error
	for _, file := range receiver.files {
		if file != nil {
			err = errors.Join(err, file.Close())
		}
	}
	if receiver.journal != nil {
		err = errors.Join(err, receiver.journal.Close())
	}
	return err
}

func (receiver *Receiver) Progress() Progress {
	receiver.mu.RLock()
	defer receiver.mu.RUnlock()
	return receiver.progress
}

func (receiver *Receiver) Missing() []Block {
	receiver.mu.RLock()
	defer receiver.mu.RUnlock()
	var missing []Block
	for _, group := range receiver.ordered {
		if group.chunk.Zero || len(group.sealed) != 0 {
			continue
		}
		available := false
		for _, entry := range group.staged {
			available = available || entry.kind != pending
		}
		if !available {
			missing = append(missing, group.chunk.Block)
		}
	}
	return missing
}

func (receiver *Receiver) ReadChunk(ctx context.Context, hash Hash) (io.ReadCloser, error) {
	receiver.mu.RLock()
	defer receiver.mu.RUnlock()
	if receiver.closed {
		return nil, os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	group := receiver.groups[hash]
	if group == nil {
		return nil, fmt.Errorf("%w: %s", ErrChunkUnavailable, hash)
	}
	data, err := receiver.readAvailable(ctx, group)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (receiver *Receiver) readAvailable(ctx context.Context, group *blockGroup) ([]byte, error) {
	if group.chunk.Zero {
		return make([]byte, group.chunk.Length), nil
	}
	var readErr error
	for _, entry := range group.staged {
		if entry.kind != pending {
			data, err := receiver.readPlacement(ctx, entry)
			if err == nil {
				return data, nil
			}
			readErr = err
		}
	}
	for _, entry := range group.sealed {
		data, err := readBlock(ctx, io.NewSectionReader(entry.reader, entry.chunk.Offset, entry.chunk.Length), entry.chunk.Block)
		if err == nil {
			return data, nil
		}
		readErr = err
	}
	return nil, errors.Join(fmt.Errorf("%w: %s", ErrChunkUnavailable, group.chunk.Hash), readErr)
}

func (receiver *Receiver) readPlacement(ctx context.Context, entry *placement) ([]byte, error) {
	return readBlock(ctx, io.NewSectionReader(receiver.files[entry.section], entry.chunk.Offset, entry.chunk.Length), entry.chunk.Block)
}

func (receiver *Receiver) Receive(ctx context.Context, fetch, reuse FetchFunc) error {
	receiver.op.Lock()
	defer receiver.op.Unlock()
	if receiver.closed {
		return os.ErrClosed
	}
	for _, group := range receiver.ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		var missing []*placement
		for _, entry := range group.staged {
			if entry.kind == pending {
				missing = append(missing, entry)
			}
		}
		if len(missing) == 0 {
			continue
		}
		data, localErr := receiver.readAvailable(ctx, group)
		kind := fromReuse
		if group.chunk.Zero {
			kind = fromZero
		} else if localErr != nil && reuse != nil && ctx.Err() == nil {
			data, localErr = fetchBlock(ctx, reuse, group.chunk.Block)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if localErr != nil {
			if fetch == nil {
				return localErr
			}
			var err error
			data, err = fetchBlock(ctx, fetch, group.chunk.Block)
			if err != nil {
				return fmt.Errorf("fetch %s: %w", group.chunk.Hash, err)
			}
			kind = fromNetwork
		}
		const checkpointBytes = 16 << 20
		perCheckpoint := max(1, checkpointBytes/len(data))
		for len(missing) != 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			count := min(len(missing), perCheckpoint)
			if err := receiver.persist(data, missing[:count], kind); err != nil {
				return fmt.Errorf("persist %s: %w", group.chunk.Hash, err)
			}
			missing = missing[count:]
			if kind == fromNetwork {
				kind = fromReuse
			}
		}
	}
	return ctx.Err()
}

func fetchBlock(ctx context.Context, fetch FetchFunc, block Block) ([]byte, error) {
	reader, err := fetch(ctx, block.Hash)
	if err != nil {
		if reader != nil {
			return nil, errors.Join(err, reader.Close())
		}
		return nil, err
	}
	if reader == nil {
		return nil, fmt.Errorf("%w: no stream for %s", ErrChunkUnavailable, block.Hash)
	}
	data, err := readBlock(ctx, reader, block)
	return data, errors.Join(err, reader.Close())
}

func (receiver *Receiver) persist(data []byte, missing []*placement, kind placementKind) error {
	var touched [2]bool
	updates := make(map[int]byte)
	for _, entry := range missing {
		if _, err := receiver.files[entry.section].WriteAt(data, entry.chunk.Offset); err != nil {
			return err
		}
		touched[entry.section] = true
		index := entry.ordinal / 8
		updates[index] |= receiver.bits[index] | 1<<(entry.ordinal%8)
	}
	for index, present := range touched {
		if present {
			if err := receiver.files[index].Sync(); err != nil {
				return err
			}
		}
	}
	for index, value := range updates {
		if _, err := receiver.journal.WriteAt([]byte{value}, journalHeaderSize+int64(index)); err != nil {
			return err
		}
	}
	if err := receiver.journal.Sync(); err != nil {
		return err
	}
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	for index, value := range updates {
		receiver.bits[index] = value
	}
	for _, entry := range missing {
		receiver.updatePlacement(entry, kind)
		if kind == fromNetwork {
			kind = fromReuse
		}
	}
	return nil
}

func (receiver *Receiver) updatePlacement(entry *placement, kind placementKind) {
	change := func(kind placementKind, length int64) {
		if kind != pending {
			receiver.progress.VerifiedBytes += length
		}
		switch kind {
		case fromNetwork:
			if length > 0 {
				receiver.progress.DownloadBytes += length
			}
		case fromReuse:
			receiver.progress.ReusedBytes += length
		case fromZero:
			receiver.progress.ZeroBytes += length
		case fromResume:
			receiver.progress.ResumedBytes += length
		}
	}
	change(entry.kind, -entry.chunk.Length)
	change(kind, entry.chunk.Length)
	entry.kind = kind
}

func (receiver *Receiver) Verify(ctx context.Context) error {
	receiver.op.Lock()
	defer receiver.op.Unlock()
	if receiver.closed {
		return os.ErrClosed
	}
	receiver.mu.Lock()
	receiver.progress.Verified = false
	complete := receiver.progress.VerifiedBytes == receiver.progress.TotalBytes
	receiver.mu.Unlock()
	if !complete {
		return ErrIncomplete
	}
	if err := receiver.plan.manifest.Verify(receiver.root); err != nil {
		return err
	}
	for index, section := range receiver.plan.manifest.Sections {
		if receiver.files[index] == nil {
			continue
		}
		info, err := receiver.files[index].Stat()
		if err != nil {
			return err
		}
		if info.Size() != section.Size {
			return fmt.Errorf("%w: unexpected %s candidate size", ErrIntegrity, section.Name)
		}
		digest := sha256.New()
		for _, entry := range receiver.staged[index] {
			data, err := receiver.readPlacement(ctx, entry)
			if err != nil {
				if errors.Is(err, ErrIntegrity) {
					return errors.Join(err, receiver.invalidate(entry))
				}
				return err
			}
			_, _ = digest.Write(data)
		}
		if Hash(digest.Sum(nil)) != section.Digest {
			return fmt.Errorf("%w: %s section digest mismatch", ErrIntegrity, section.Name)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	receiver.mu.Lock()
	receiver.progress.Verified = true
	receiver.mu.Unlock()
	return nil
}

func (receiver *Receiver) invalidate(entry *placement) error {
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	receiver.updatePlacement(entry, pending)
	markBit(receiver.bits, entry.ordinal, false)
	index := entry.ordinal / 8
	if _, err := receiver.journal.WriteAt(receiver.bits[index:index+1], journalHeaderSize+int64(index)); err != nil {
		return err
	}
	return receiver.journal.Sync()
}

func (receiver *Receiver) SectionPath(name SectionName) (string, bool) {
	receiver.mu.RLock()
	defer receiver.mu.RUnlock()
	if receiver.closed || !receiver.progress.Verified {
		return "", false
	}
	for index, section := range receiver.plan.manifest.Sections {
		if section.Name == name && receiver.files[index] != nil {
			return filepath.Join(receiver.dir, candidateNames[index]), true
		}
	}
	return "", false
}
