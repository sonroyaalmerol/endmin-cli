package segment

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	segmentsDirName     = "segments"
	manifestsDirName    = "manifests"
	lockName            = "LOCK"
	defaultSegmentBytes = 64 << 20
	dirPerm             = 0o700
	filePerm            = 0o600
)

var (
	ErrCheckpointAhead = errors.New("segment: the checkpoint is newer than the last committed manifest")
	ErrRetired         = errors.New("segment: the segment was retired from the log")
	ErrReadOnly        = errors.New("segment: the log is open for reading only")
)

type Location struct {
	Segment uint64
	Offset  int64
	Length  int64
}

type Options struct {
	SegmentBytes int64
	Checkpoint   uint64
	Replay       func(Location, Record) error
	ReadOnly     bool
}

type Log struct {
	segmentsDir  string
	manifestsDir string
	segmentBytes int64
	readOnly     bool

	writeMu sync.Mutex
	hasher  hash.Hash

	readersMu sync.Mutex
	readers   map[uint64]segmentFile

	removalMu sync.RWMutex
}

type segmentFile interface {
	io.ReaderAt
	io.Closer
}

type Batch struct {
	segment uint64
	base    int64
	frames  []byte
}

func (b *Batch) Append(kind, flags byte, payload []byte) (Location, error) {
	start := len(b.frames)
	frames, err := appendFrame(b.frames, kind, flags, payload)
	if err != nil {
		return Location{}, err
	}
	b.frames = frames
	return Location{Segment: b.segment, Offset: b.base + int64(start), Length: int64(len(frames) - start)}, nil
}

type frameError struct {
	at    Location
	cause error
}

func (e *frameError) Error() string {
	return fmt.Sprintf("segment %d at offset %d: %v", e.at.Segment, e.at.Offset, e.cause)
}

func (e *frameError) Unwrap() error { return e.cause }

func (e *frameError) endsSegment(tail Segment, sizeOnDisk int64) bool {
	if e.at.Segment != tail.ID {
		return false
	}
	return errors.Is(e.cause, ErrTorn) && sizeOnDisk < tail.Watermark ||
		errors.Is(e.cause, ErrCorrupt) && e.at.Offset+e.at.Length == tail.Watermark
}

func Open(dir string, options Options) (_ *Log, err error) {
	log := &Log{
		segmentsDir:  filepath.Join(dir, segmentsDirName),
		manifestsDir: filepath.Join(dir, manifestsDirName),
		segmentBytes: options.SegmentBytes,
		readers:      map[uint64]segmentFile{},
		readOnly:     options.ReadOnly,
	}
	if log.segmentBytes <= 0 {
		log.segmentBytes = defaultSegmentBytes
	}
	if options.ReadOnly {
		return log, nil
	}
	for _, path := range []string{log.segmentsDir, log.manifestsDir} {
		if err := os.MkdirAll(path, dirPerm); err != nil {
			return nil, fmt.Errorf("segment: create %s: %w", path, err)
		}
	}
	if err := log.exclusively(func() error { return log.recover(options) }); err != nil {
		return nil, errors.Join(fmt.Errorf("segment: recover %s: %w", dir, err), log.Close())
	}
	return log, nil
}

func (l *Log) exclusively(fn func() error) (err error) {
	if l.readOnly {
		return ErrReadOnly
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	unlock, err := fileio.Lock(filepath.Join(l.manifestsDir, lockName))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return fn()
}

func (l *Log) recover(options Options) error {
	manifest, err := loadCurrent(l.manifestsDir)
	if err != nil {
		return err
	}
	if options.Checkpoint > manifest.Number {
		return fmt.Errorf("%w: %d > %d", ErrCheckpointAhead, options.Checkpoint, manifest.Number)
	}
	replay := options.Replay != nil && options.Checkpoint != manifest.Number
	var from Location
	if replay {
		if from, err = l.endOfManifest(options.Checkpoint); err != nil {
			return err
		}
	}
	if tail := manifest.tail(); tail.ID != 0 {
		info, err := os.Stat(l.segmentPath(tail.ID))
		if err != nil {
			return err
		}
		if info.Size() < tail.Watermark {
			skip := func(Location, Record) error { return nil }
			if err := l.scanDiscardingTail(&manifest, Location{Segment: tail.ID}, skip); err != nil {
				return err
			}
		}
	}
	if !replay {
		return nil
	}
	return l.scanDiscardingTail(&manifest, from, options.Replay)
}

func (l *Log) endOfManifest(number uint64) (Location, error) {
	if number == 0 {
		return Location{}, nil
	}
	manifest, err := loadManifest(l.manifestsDir, number)
	if errors.Is(err, fs.ErrNotExist) {
		return Location{}, nil
	}
	if err != nil {
		return Location{}, err
	}
	tail := manifest.tail()
	return Location{Segment: tail.ID, Offset: tail.Watermark}, nil
}

func (l *Log) scanDiscardingTail(manifest *Manifest, from Location, visit func(Location, Record) error) error {
	err := l.scan(*manifest, from, visit)
	var broken *frameError
	if !errors.As(err, &broken) {
		return err
	}
	info, statErr := os.Stat(l.segmentPath(broken.at.Segment))
	if statErr != nil {
		return errors.Join(err, statErr)
	}
	if !broken.endsSegment(manifest.tail(), info.Size()) {
		return err
	}
	tail := &manifest.Segments[len(manifest.Segments)-1]
	tail.Watermark = broken.at.Offset
	hasher, err := l.hashSegment(*tail)
	if err != nil {
		return err
	}
	tail.Digest = hasher.Sum(nil)
	manifest.Number, err = publishManifest(l.manifestsDir, *manifest)
	return err
}

func (l *Log) Write(fill func(*Batch) error) (number uint64, err error) {
	err = l.exclusively(func() error {
		manifest, err := loadCurrent(l.manifestsDir)
		if err != nil {
			return err
		}
		number = manifest.Number
		if tail := manifest.tail(); tail.ID == 0 || tail.Watermark >= l.segmentBytes {
			manifest.Segments = append(manifest.Segments, Segment{ID: tail.ID + 1})
		}
		tail := &manifest.Segments[len(manifest.Segments)-1]
		pooled := takeBuffers()
		defer pooled.release()
		batch := &Batch{segment: tail.ID, base: tail.Watermark, frames: pooled.frame[:0]}
		err = fill(batch)
		pooled.frame = batch.frames
		if err != nil || len(batch.frames) == 0 {
			return err
		}
		if err := l.writeSegment(tail, batch.frames); err != nil {
			return fmt.Errorf("segment: write segment %d: %w", tail.ID, err)
		}
		number, err = publishManifest(l.manifestsDir, manifest)
		return err
	})
	return number, err
}

func (l *Log) Append(kind, flags byte, payload []byte) (at Location, number uint64, err error) {
	number, err = l.Write(func(batch *Batch) error {
		at, err = batch.Append(kind, flags, payload)
		return err
	})
	return at, number, err
}

func (l *Log) writeSegment(tail *Segment, frames []byte) (err error) {
	file, err := os.OpenFile(l.segmentPath(tail.ID), os.O_RDWR|os.O_CREATE, filePerm)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() < tail.Watermark {
		return fmt.Errorf("%w: %d committed bytes, %d on disk", ErrTorn, tail.Watermark, info.Size())
	}
	if err := file.Truncate(tail.Watermark); err != nil {
		return err
	}
	if _, err := file.WriteAt(frames, tail.Watermark); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if tail.Watermark == 0 {
		if err := fileio.SyncDir(l.segmentsDir); err != nil {
			return err
		}
	}
	if l.hasher == nil || !bytes.Equal(l.hasher.Sum(nil), tail.Digest) {
		if l.hasher, err = l.hashSegment(*tail); err != nil {
			return err
		}
	}
	if _, err := l.hasher.Write(frames); err != nil {
		return err
	}
	tail.Watermark += int64(len(frames))
	tail.Digest = l.hasher.Sum(nil)
	return nil
}

func (l *Log) hashSegment(segment Segment) (hash.Hash, error) {
	l.removalMu.RLock()
	defer l.removalMu.RUnlock()
	file, err := l.reader(segment.ID)
	if err != nil {
		return nil, err
	}
	hasher := sha256.New()
	n, err := io.Copy(hasher, io.NewSectionReader(file, 0, segment.Watermark))
	if err != nil {
		return nil, err
	}
	if n != segment.Watermark {
		return nil, fmt.Errorf("%w: segment %d has %d of %d committed bytes", ErrTorn, segment.ID, n, segment.Watermark)
	}
	return hasher, nil
}

func (l *Log) Sealed(before time.Time) ([]uint64, error) {
	manifest, err := loadCurrent(l.manifestsDir)
	if err != nil {
		return nil, err
	}
	var sealed []uint64
	for _, segment := range manifest.Segments {
		if segment.ID == manifest.tail().ID {
			continue
		}
		info, err := os.Stat(l.segmentPath(segment.ID))
		if err != nil {
			return nil, err
		}
		if info.ModTime().Before(before) {
			sealed = append(sealed, segment.ID)
		}
	}
	return sealed, nil
}

func (l *Log) ScanSegment(id uint64, visit func(Location, Record) error) error {
	manifest, err := loadCurrent(l.manifestsDir)
	if err != nil {
		return err
	}
	for _, segment := range manifest.Segments {
		if segment.ID == id {
			return l.scan(Manifest{Segments: []Segment{segment}}, Location{Segment: id}, visit)
		}
	}
	return fmt.Errorf("%w: segment %d", ErrRetired, id)
}

func (l *Log) Retire(ids []uint64) error {
	return l.exclusively(func() error {
		manifest, err := loadCurrent(l.manifestsDir)
		if err != nil {
			return err
		}
		tail := manifest.tail().ID
		var retired []uint64
		manifest.Segments = slices.DeleteFunc(manifest.Segments, func(segment Segment) bool {
			if segment.ID == tail || !slices.Contains(ids, segment.ID) {
				return false
			}
			retired = append(retired, segment.ID)
			return true
		})
		if len(retired) == 0 {
			return nil
		}
		if _, err := publishManifest(l.manifestsDir, manifest); err != nil {
			return err
		}
		var errs []error
		for _, id := range retired {
			errs = append(errs, l.removeSegment(id))
		}
		return errors.Join(errs...)
	})
}

func (l *Log) removeSegment(id uint64) error {
	l.removalMu.Lock()
	defer l.removalMu.Unlock()
	l.readersMu.Lock()
	defer l.readersMu.Unlock()
	var closeErr error
	if file, ok := l.readers[id]; ok {
		delete(l.readers, id)
		closeErr = file.Close()
	}
	return errors.Join(closeErr, os.Remove(l.segmentPath(id)))
}

func (l *Log) retiredOr(id uint64, cause error) error {
	manifest, err := loadCurrent(l.manifestsDir)
	if err != nil {
		return errors.Join(cause, err)
	}
	if id >= manifest.tail().ID || slices.ContainsFunc(manifest.Segments, func(segment Segment) bool { return segment.ID == id }) {
		return cause
	}
	return fmt.Errorf("%w: segment %d", ErrRetired, id)
}

func (l *Log) Read(at Location, visit func(Record) error) error {
	pooled := takeBuffers()
	defer pooled.release()
	record, err := l.readRecord(at, pooled)
	if err != nil {
		return l.retiredOr(at.Segment, err)
	}
	return visit(record)
}

func (l *Log) readRecord(at Location, into *buffers) (Record, error) {
	l.removalMu.RLock()
	defer l.removalMu.RUnlock()
	file, err := l.reader(at.Segment)
	if err != nil {
		return Record{}, err
	}
	record, length, err := readFrame(io.NewSectionReader(file, at.Offset, at.Length), 0, into)
	if err == nil && length != at.Length {
		err = fmt.Errorf("%w: record is %d bytes, not %d", ErrCorrupt, length, at.Length)
	}
	if err != nil {
		return Record{}, &frameError{at: at, cause: err}
	}
	return record, nil
}

func (l *Log) Scan(from Location, visit func(Location, Record) error) error {
	manifest, err := loadCurrent(l.manifestsDir)
	if err != nil {
		return err
	}
	return l.scan(manifest, from, visit)
}

func (l *Log) scan(manifest Manifest, from Location, visit func(Location, Record) error) error {
	pooled := takeBuffers()
	defer pooled.release()
	for _, segment := range manifest.Segments {
		if segment.ID < from.Segment {
			continue
		}
		section := io.NewSectionReader(segmentSource{log: l, id: segment.ID}, 0, segment.Watermark)
		var offset int64
		if segment.ID == from.Segment {
			offset = from.Offset
		}
		for offset < segment.Watermark {
			record, length, err := l.readGuarded(section, offset, pooled)
			at := Location{Segment: segment.ID, Offset: offset, Length: length}
			if err != nil {
				return l.retiredOr(segment.ID, &frameError{at: at, cause: err})
			}
			if err := visit(at, record); err != nil {
				return err
			}
			offset += length
		}
	}
	return nil
}

func (l *Log) readGuarded(source io.ReaderAt, offset int64, into *buffers) (Record, int64, error) {
	l.removalMu.RLock()
	defer l.removalMu.RUnlock()
	return readFrame(source, offset, into)
}

type segmentSource struct {
	log *Log
	id  uint64
}

func (s segmentSource) ReadAt(into []byte, offset int64) (int, error) {
	file, err := s.log.reader(s.id)
	if err != nil {
		return 0, err
	}
	return file.ReadAt(into, offset)
}

func (l *Log) Manifest() (Manifest, error) {
	return loadCurrent(l.manifestsDir)
}

func (l *Log) Verify() error {
	manifest, err := loadCurrent(l.manifestsDir)
	if err != nil {
		return err
	}
	for _, segment := range manifest.Segments {
		hasher, err := l.hashSegment(segment)
		if err != nil {
			return l.retiredOr(segment.ID, err)
		}
		if !bytes.Equal(hasher.Sum(nil), segment.Digest) {
			return fmt.Errorf("%w: segment %d", ErrCorrupt, segment.ID)
		}
	}
	return nil
}

func (l *Log) segmentPath(id uint64) string {
	return filepath.Join(l.segmentsDir, fmt.Sprintf("seg-%06d.zst", id))
}

func (l *Log) reader(id uint64) (segmentFile, error) {
	l.readersMu.Lock()
	defer l.readersMu.Unlock()
	if file, ok := l.readers[id]; ok {
		return file, nil
	}
	file, err := os.Open(l.segmentPath(id))
	if err != nil {
		return nil, err
	}
	l.readers[id] = file
	return file, nil
}

func (l *Log) Close() error {
	l.readersMu.Lock()
	defer l.readersMu.Unlock()
	var errs []error
	for id, file := range l.readers {
		errs = append(errs, file.Close())
		delete(l.readers, id)
	}
	return errors.Join(errs...)
}
