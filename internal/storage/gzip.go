package storage

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

// Suffix ends the name of a compressed file.
const Suffix = ".gz"

// ErrChanged says a file was written to while it was compressed; it is kept
// as it was.
var ErrChanged = errors.New("storage: the file is still in use")

const (
	trailerSize = 4
	// presizeLimit bounds how far the size a file claims is trusted.
	presizeLimit = 256 << 20
)

// writers are reused: each holds most of a megabyte.
var writers = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func Compressed(path string) bool { return strings.HasSuffix(path, Suffix) }

// Compress replaces path with path+Suffix, with the same time of change, and
// returns the new size. note, at most 64 KiB, can be read back without
// unpacking the file; see Note.
func Compress(path string, note []byte) (size int64, err error) {
	in, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	// Windows does not remove a file that is open.
	closeIn := sync.OnceValue(in.Close)
	defer base.JoinErr(&err, closeIn)
	before, err := in.Stat()
	if err != nil {
		return 0, err
	}
	out, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return 0, err
	}
	placed := false
	defer func() {
		if !placed {
			err = errors.Join(err, base.IgnoreClosed(out.Close()), os.Remove(out.Name()))
		}
	}()
	if err := pack(out, in, note); err != nil {
		return 0, err
	}
	packed, err := out.Stat()
	if err != nil {
		return 0, err
	}
	if err := errors.Join(out.Sync(), out.Close(), closeIn()); err != nil {
		return 0, err
	}
	if err := os.Chtimes(out.Name(), before.ModTime(), before.ModTime()); err != nil {
		return 0, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return 0, fmt.Errorf("%w: %s", ErrChanged, path)
	}
	if err := os.Rename(out.Name(), path+Suffix); err != nil {
		return 0, err
	}
	placed = true
	return packed.Size(), os.Remove(path)
}

func pack(out io.Writer, in io.Reader, note []byte) error {
	w, ok := writers.Get().(*gzip.Writer)
	if !ok {
		w = gzip.NewWriter(out)
	}
	defer writers.Put(w)
	w.Reset(out)
	w.Extra = note
	if _, err := io.Copy(w, in); err != nil {
		return err
	}
	return w.Close()
}

// Reader reads a file, unpacking it when it is compressed.
type Reader struct {
	io.Reader
	file *os.File
	// Note is what Compress was given; nil for a file that is not compressed.
	Note []byte
}

func (r *Reader) Close() error { return r.file.Close() }

func Open(path string) (*Reader, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !Compressed(path) {
		return &Reader{Reader: file, file: file}, nil
	}
	unpacked, err := gzip.NewReader(bufio.NewReader(file))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("storage: %s: %w", path, err), file.Close())
	}
	return &Reader{Reader: unpacked, file: file, Note: unpacked.Extra}, nil
}

// ReadFile is os.ReadFile for a file that may be compressed.
func ReadFile(path string) (data []byte, err error) {
	if !Compressed(path) {
		return os.ReadFile(path)
	}
	in, err := Open(path)
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, in.Close)
	size, err := unpackedSize(in.file)
	if err != nil {
		return nil, err
	}
	// The exact size, so that nothing is copied to a larger buffer.
	data = make([]byte, size)
	n, err := io.ReadFull(in, data)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	rest, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	return append(data[:n], rest...), nil
}

// unpackedSize is what a gzip file says about its contents, at its end.
func unpackedSize(file *os.File) (int64, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	var trailer [trailerSize]byte
	if _, err := file.ReadAt(trailer[:], info.Size()-trailerSize); err != nil {
		return 0, err
	}
	return min(int64(binary.LittleEndian.Uint32(trailer[:])), presizeLimit), nil
}

// Unpack undoes Compress and returns the path of the plain file.
func Unpack(path string) (plain string, err error) {
	plain = strings.TrimSuffix(path, Suffix)
	in, err := Open(path)
	if err != nil {
		return "", err
	}
	closeIn := sync.OnceValue(in.Close)
	defer base.JoinErr(&err, closeIn)
	info, err := in.file.Stat()
	if err != nil {
		return "", err
	}
	out, err := os.CreateTemp(filepath.Dir(plain), "."+filepath.Base(plain)+".*.tmp")
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(out, in)
	if err := errors.Join(copyErr, out.Sync(), out.Close(), closeIn(), os.Chmod(out.Name(), info.Mode().Perm())); err != nil {
		return "", errors.Join(err, os.Remove(out.Name()))
	}
	if err := fileio.Replace(out.Name(), plain); err != nil {
		return "", errors.Join(err, os.Remove(out.Name()))
	}
	return plain, os.Remove(path)
}
