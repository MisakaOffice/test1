package nativevhd

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	currentName          = ".selection.json"
	journalName          = ".transaction.json"
	nextName             = ".next.vhdx"
	restoreJournalSchema = 3
)

var transactionID = regexp.MustCompile(`^[A-Z2-7]{26}$`)

type currentRecord struct {
	Schema    int       `json:"schema"`
	Selection Selection `json:"selection"`
}

type imageID struct {
	File string `json:"file_write_guid"`
	Data string `json:"data_write_guid"`
}

func stamp(child *childImage) imageID {
	return imageID{File: child.FileWriteGUID.String(), Data: child.DataWriteGUID.String()}
}

func (id imageID) valid() bool {
	file, fileErr := vhdx.ParseGUID(id.File)
	data, dataErr := vhdx.ParseGUID(id.Data)
	return fileErr == nil && dataErr == nil && !file.IsZero() && !data.IsZero() && file.String() == id.File && data.String() == id.Data
}

type journal struct {
	Schema       int        `json:"schema"`
	ID           string     `json:"id"`
	From         *Selection `json:"from"`
	To           Selection  `json:"to"`
	Before       imageID    `json:"before"`
	After        imageID    `json:"after"`
	Reset        bool       `json:"reset"`
	Parked       bool       `json:"parked"`
	BeforeSHA256 string     `json:"before_sha256,omitempty"`
	AfterSHA256  string     `json:"after_sha256,omitempty"`
}

func (entry journal) valid() bool {
	if !transactionID.MatchString(entry.ID) || !entry.To.valid() || !entry.After.valid() {
		return false
	}
	if entry.restoring() {
		return entry.From != nil && *entry.From == entry.To && entry.Before.valid() && !entry.Reset && !entry.Parked &&
			digestPattern.MatchString(entry.BeforeSHA256) && digestPattern.MatchString(entry.AfterSHA256) && entry.BeforeSHA256 != entry.AfterSHA256
	}
	if entry.Schema != bootLayout || entry.BeforeSHA256 != "" || entry.AfterSHA256 != "" {
		return false
	}
	if entry.From == nil {
		return !entry.Reset && !entry.Parked && entry.Before == (imageID{})
	}
	return entry.From.valid() && entry.Before.valid() && entry.Before != entry.After &&
		(entry.Reset == (*entry.From == entry.To)) && (!entry.Reset || !entry.Parked)
}

func (entry journal) restoring() bool { return entry.Schema == restoreJournalSchema }

func (entry journal) replacesCurrent() bool { return entry.Reset || entry.restoring() }

func (entry journal) source() string {
	if entry.restoring() {
		return desktopStageName
	}
	if entry.Parked {
		return parkedName(entry.To)
	}
	return nextName
}

func (entry journal) preserved() string {
	if entry.From == nil {
		return ""
	}
	if entry.replacesCurrent() {
		return "recovery-" + entry.To.BaseKey() + "-" + entry.To.Role + "-" + entry.ID + ".vhdx"
	}
	return parkedName(*entry.From)
}

func (cache *store) requireNoJournal() error {
	for _, name := range []string{baseImportName, journalName, desktopStageName} {
		if found, err := present(cache.boot, name); err != nil {
			return err
		} else if found {
			return ErrRecoveryPending
		}
	}
	return nil
}

func (cache *store) readCurrent() (*Selection, error) {
	if cache.boot == nil {
		return nil, nil
	}
	var record currentRecord
	if err := readJSON(cache.boot, currentName, &record); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if record.Schema == 1 {
		return nil, ErrLegacyLayout
	}
	if record.Schema != bootLayout || !record.Selection.valid() {
		return nil, errors.New("invalid current native VHDX selection")
	}
	return &record.Selection, nil
}

func (cache *store) current(ctx context.Context) (*Selection, *childImage, error) {
	selection, err := cache.readCurrent()
	if err != nil {
		return nil, nil, err
	}
	if selection == nil {
		if found, err := present(cache.boot, activeName); err != nil {
			return nil, nil, err
		} else if found {
			return nil, nil, errors.New("active.vhdx has no recorded selection; refusing to adopt it")
		}
		return nil, nil, nil
	}
	if err := cache.requireNoParked(*selection); err != nil {
		return nil, nil, err
	}
	base, err := cache.loadBase(ctx, *selection)
	if err != nil {
		return nil, nil, err
	}
	child, err := cache.verifyChild(*selection, base, activeName, 1)
	if err != nil {
		return nil, nil, err
	}
	if err := cache.checkChildAllocation(ctx, activeName, child, 1); err != nil {
		return nil, nil, err
	}
	return selection, child, nil
}

func (cache *store) requireNoParked(selection Selection) error {
	if duplicate, err := present(cache.boot, parkedName(selection)); err != nil {
		return err
	} else if duplicate {
		return errors.New("current selection also has a parked working child")
	}
	return nil
}

func (cache *store) activate(ctx context.Context, selection Selection, current *Selection, previous *childImage, base baseImage, reset bool) (Status, error) {
	isParked, err := present(cache.boot, parkedName(selection))
	if err != nil {
		return Status{}, err
	}
	if isParked && current == nil {
		return Status{}, errors.New("parked child exists without a recorded active selection")
	}
	entry := journal{Schema: bootLayout, ID: rand.Text(), From: current, To: selection, Reset: reset, Parked: isParked}
	if previous != nil {
		entry.Before = stamp(previous)
		if exists, err := present(cache.boot, entry.preserved()); err != nil || exists {
			return Status{}, errors.Join(err, errors.New("refusing to replace a preserved working child"))
		}
	}
	if err := removeStage(cache.boot, nextName); err != nil {
		return Status{}, err
	}
	if !isParked {
		defer func() {
			if exists, err := present(cache.boot, journalName); err == nil && !exists {
				_ = removeStage(cache.boot, nextName)
			}
		}()
	}
	var incoming *childImage
	metadataBytes := childMetadata(base.info.VirtualDiskSize, base.info.LogicalSectorSize, workingBlockSize)
	required := max(cache.growth(previous)+metadataBytes, childSpace(base.info.VirtualDiskSize, base.info.LogicalSectorSize, workingBlockSize))
	if isParked {
		incoming, err = cache.verifyChild(selection, base, entry.source(), 1)
		if err != nil {
			return Status{}, err
		}
		if err := cache.checkChildAllocation(ctx, entry.source(), incoming, 1); err != nil {
			return Status{}, err
		}
		required = max(cache.growth(previous), cache.growth(incoming))
	}
	if exists, err := present(cache.boot, blankName(selection)); err != nil {
		return Status{}, err
	} else if !exists {
		if isParked || reset {
			return Status{}, errors.New("working child has no blank VHDX template")
		}
		required += metadataBytes
	}
	if err := cache.need(required); err != nil {
		return Status{}, err
	}
	blank, err := cache.blank(ctx, selection, base, true)
	if err != nil {
		return Status{}, err
	}
	if !isParked {
		if err := cache.createChild(ctx, selection, nextName, base.info, blank.BlockSize); err != nil {
			return Status{}, err
		}
		incoming, err = cache.verifyChild(selection, base, nextName, 1)
		if err != nil {
			return Status{}, err
		}
		if err := syncDirectory(cache.boot); err != nil {
			return Status{}, err
		}
	}
	if err := cache.need(max(cache.growth(previous), cache.growth(incoming))); err != nil {
		return Status{}, err
	}
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	entry.After = stamp(incoming)
	if !entry.valid() {
		return Status{}, errors.New("working child identities do not allow a safe native VHDX transaction")
	}
	if err := writeJSON(cache.boot, journalName, entry, false); err != nil {
		return Status{}, err
	}
	if err := cache.finish(ctx, entry); err != nil {
		return Status{}, errors.Join(ErrRecoveryPending, err)
	}
	status, err := cache.status(ctx, selection, &selection, incoming)
	if reset {
		status.RecoveryPath = cache.bootPath(entry.preserved())
	}
	return status, err
}

func (cache *store) recover(ctx context.Context) (*journal, error) {
	activeJournal, err := present(cache.boot, journalName)
	if err != nil {
		return nil, err
	}
	baseJournal, err := present(cache.boot, baseImportName)
	if err != nil {
		return nil, err
	}
	stagedRestore, err := present(cache.boot, desktopStageName)
	if err != nil {
		return nil, err
	}
	if stagedRestore && (!activeJournal || baseJournal) {
		return nil, errors.Join(ErrRecoveryPending, errors.New("staged desktop VHDX has no unambiguous restore journal"))
	}
	if activeJournal && baseJournal {
		return nil, errors.Join(ErrRecoveryPending, errors.New("overlapping parent import and active selection journals"))
	}
	if _, err := cache.readCurrent(); err != nil {
		return nil, err
	}
	var entry journal
	if err := readJSON(cache.boot, journalName, &entry); errors.Is(err, fs.ErrNotExist) {
		return nil, cache.recoverBaseImport(ctx)
	} else if err != nil {
		return nil, errors.Join(ErrRecoveryPending, err)
	}
	if entry.Schema == 1 {
		return nil, ErrLegacyLayout
	}
	if !entry.valid() || (stagedRestore && !entry.restoring()) {
		return nil, errors.Join(ErrRecoveryPending, errors.New("invalid native VHDX transaction journal"))
	}
	if err := cache.recoverBaseImport(ctx); err != nil {
		return nil, err
	}
	if err := cache.finish(ctx, entry); err != nil {
		return nil, errors.Join(ErrRecoveryPending, err)
	}
	return &entry, nil
}

func (cache *store) finish(ctx context.Context, entry journal) error {
	current, err := cache.readCurrent()
	if err != nil {
		return err
	}
	isNewSelection := current != nil && *current == entry.To
	if !isNewSelection && !equalSelection(current, entry.From) {
		return errors.New("transaction does not match the recorded current selection")
	}
	var active *childImage
	var installed bool
	if entry.restoring() {
		if err := cache.requireNoParked(entry.To); err != nil {
			return err
		}
		staged, err := present(cache.boot, entry.source())
		if err != nil {
			return err
		}
		installed = !staged
	} else {
		active, err = cache.inspectChild(activeName, 2)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		installed = active != nil && stamp(active) == entry.After
	}
	base, err := cache.loadBase(ctx, entry.To)
	if err != nil {
		return err
	}
	if _, err := cache.blank(ctx, entry.To, base, false); err != nil {
		return err
	}
	if installed {
		if err := cache.verifyInstalled(ctx, entry, base); err != nil {
			return err
		}
	} else {
		if isNewSelection && !entry.replacesCurrent() {
			return errors.New("transaction selection changed without installing the new active VHDX")
		}
		incoming, err := cache.verifyTransactionChild(ctx, entry.To, base, entry.source(), entry.After, entry.AfterSHA256, 1)
		if err != nil {
			return err
		}
		if entry.restoring() {
			if err := cache.need(cache.growth(incoming)); err != nil {
				return err
			}
		}
		if entry.From == nil {
			if active != nil {
				return errors.New("unexpected active VHDX before initial selection")
			}
		} else if err := cache.preserveCurrent(ctx, entry); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := cache.boot.Rename(entry.source(), activeName); err != nil {
			return err
		}
		if err := syncDirectory(cache.boot); err != nil {
			return err
		}
		if err := cache.verifyInstalled(ctx, entry, base); err != nil {
			return err
		}
	}
	if !isNewSelection {
		if err := writeJSON(cache.boot, currentName, currentRecord{Schema: bootLayout, Selection: entry.To}, current != nil); err != nil {
			return err
		}
	}
	if err := syncDirectory(cache.boot); err != nil {
		return err
	}
	if err := cache.boot.Remove(journalName); err != nil {
		return err
	}
	return syncDirectory(cache.boot)
}

func (cache *store) preserveCurrent(ctx context.Context, entry journal) error {
	base, err := cache.loadBase(ctx, *entry.From)
	if err != nil {
		return err
	}
	name := entry.preserved()
	exists, err := present(cache.boot, name)
	if err != nil {
		return err
	}
	links := uint64(1)
	if exists {
		links++
	}
	if _, err := cache.verifyTransactionChild(ctx, *entry.From, base, activeName, entry.Before, entry.BeforeSHA256, links); err != nil {
		return err
	}
	if exists {
		active, activeErr := cache.boot.Lstat(activeName)
		saved, savedErr := cache.boot.Lstat(name)
		if err := errors.Join(activeErr, savedErr); err != nil {
			return err
		}
		if !os.SameFile(active, saved) {
			return errors.New("existing preservation path is not linked to the recorded active VHDX")
		}
	} else {
		file, _, err := openRegular(cache.boot, activeName, os.O_RDWR, 1)
		if err != nil {
			return err
		}
		if err := errors.Join(file.Sync(), file.Close()); err != nil {
			return err
		}
		if err := cache.boot.Link(activeName, name); err != nil {
			return fmt.Errorf("preserve current working VHDX: %w", err)
		}
	}
	return syncDirectory(cache.boot)
}

func (cache *store) verifyInstalled(ctx context.Context, entry journal, base baseImage) error {
	if exists, err := present(cache.boot, entry.source()); err != nil || exists {
		return errors.Join(err, errors.New("transaction work file still exists after installation"))
	}
	if _, err := cache.verifyTransactionChild(ctx, entry.To, base, activeName, entry.After, entry.AfterSHA256, 1); err != nil {
		return err
	}
	if entry.From != nil {
		oldBase, err := cache.loadBase(ctx, *entry.From)
		if err != nil {
			return err
		}
		_, err = cache.verifyTransactionChild(ctx, *entry.From, oldBase, entry.preserved(), entry.Before, entry.BeforeSHA256, 1)
		return err
	}
	return nil
}

func (cache *store) verifyTransactionChild(ctx context.Context, selection Selection, base baseImage, name string, expected imageID, digest string, links uint64) (*childImage, error) {
	child, err := cache.verifyChild(selection, base, name, links)
	if err != nil {
		return nil, err
	}
	if child.props.links != links || stamp(child) != expected {
		return nil, fmt.Errorf("%q does not match its journaled identity or link count", name)
	}
	if err := cache.checkChildAllocation(ctx, name, child, links); err != nil {
		return nil, err
	}
	if digest != "" {
		if err := checkDesktopSize(child.FileSize, base); err != nil {
			return nil, err
		}
		actual, err := cache.desktopChildSHA(ctx, name, child, links)
		if err != nil {
			return nil, err
		}
		if actual != digest {
			return nil, fmt.Errorf("%q does not match its journaled SHA-256", name)
		}
	}
	return child, nil
}

func equalSelection(left, right *Selection) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
