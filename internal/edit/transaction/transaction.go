// Package transaction writes several edited files as one change. A file is
// compared with what was read right before it is replaced, and a failed write
// puts back the files written before it that still hold what was written.
//
// A file is replaced by renaming another over it. A change that someone else
// makes between the comparison and the rename is lost, and a file with more
// than one hard link is cut off from its other names.
package transaction

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/borrow"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
)

var (
	ErrChanged    = errors.New("the file changed while the edits were prepared; read it again")
	ErrRepeated   = errors.New("the file is in the transaction twice")
	ErrNotRegular = errors.New("not a regular file")
)

type Status string

const (
	Untouched  Status = "not written"
	Restored   Status = "restored"
	Kept       Status = "left alone, as someone else changed it after it was written; it may still hold its edit"
	Unrestored Status = "NOT restored, it may still hold its edit"
)

type Outcome struct {
	Shown  string
	Status Status
	Err    error
}

type Failure struct {
	Cause error
	Files []Outcome
}

func (f *Failure) Unwrap() error { return f.Cause }

func (f *Failure) Error() string {
	written := func(file Outcome) bool { return file.Status != Untouched }
	if !slices.ContainsFunc(f.Files, written) {
		return fmt.Sprintf("%v\nNo file was written.", f.Cause)
	}
	var out base.TextBuffer
	out.Addf("%v\nThe edits were rolled back. Each file now:", f.Cause)
	for _, file := range f.Files {
		out.Addf("\n- %s: %s", file.Shown, file.Status)
		if file.Err != nil {
			out.Addf(" (%v)", file.Err)
		}
	}
	return out.String()
}

type File struct {
	Path   string
	Shown  string
	Before string
	After  string

	original string
	crlf     bool
}

func Open(path, shown string) (*File, error) {
	original, _, err := read(path)
	if err != nil {
		return nil, err
	}
	file := &File{Path: path, Shown: shown, Before: original, original: original, crlf: edit.UsesCRLF(original)}
	if file.crlf {
		file.Before = strings.ReplaceAll(original, "\r\n", "\n")
	}
	file.After = file.Before
	return file, nil
}

func (f *File) Changed() bool { return f.Before != f.After }

func (f *File) updated() string {
	if f.crlf {
		return strings.ReplaceAll(f.After, "\n", "\r\n")
	}
	return f.After
}

func read(path string) (string, fs.FileMode, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("%s: %w", path, ErrNotRegular)
	}
	content, err := os.ReadFile(path)
	return borrow.Own(content), info.Mode().Perm(), err
}

type writeFile func(path string, content []byte, mode fs.FileMode) error

func Apply(ctx context.Context, files []*File) error { return apply(ctx, files, fileio.WriteAtomic) }

func apply(ctx context.Context, files []*File, write writeFile) error {
	changed := slices.DeleteFunc(slices.Clone(files), func(f *File) bool { return !f.Changed() })
	seen := make(map[string]bool, len(changed))
	for _, file := range changed {
		err := file.ready()
		if seen[file.Path] {
			err = ErrRepeated
		}
		if err != nil {
			return rollBack(changed, 0, fmt.Errorf("%s: %w", file.Shown, err), write)
		}
		seen[file.Path] = true
	}
	for i, file := range changed {
		attempted, err := file.replace(ctx, write)
		if err == nil {
			continue
		}
		written := i
		if attempted {
			written++
		}
		return rollBack(changed, written, fmt.Errorf("%s: %w", file.Shown, err), write)
	}
	return nil
}

func (f *File) ready() error {
	if _, err := f.current(); err != nil {
		return err
	}
	handle, err := os.OpenFile(f.Path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	return handle.Close()
}

func (f *File) current() (fs.FileMode, error) {
	content, mode, err := read(f.Path)
	if err == nil && content != f.original {
		err = ErrChanged
	}
	return mode, err
}

func (f *File) replace(ctx context.Context, write writeFile) (attempted bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	mode, err := f.current()
	if err != nil {
		return false, err
	}
	return true, write(f.Path, []byte(f.updated()), mode)
}

func rollBack(files []*File, written int, cause error, write writeFile) error {
	outcomes := make([]Outcome, len(files))
	for i, file := range slices.Backward(files) {
		outcomes[i] = Outcome{Shown: file.Shown, Status: Untouched}
		if i < written {
			outcomes[i].Status, outcomes[i].Err = file.restore(write)
		}
	}
	return &Failure{Cause: cause, Files: outcomes}
}

func (f *File) restore(write writeFile) (Status, error) {
	content, mode, err := read(f.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, ErrNotRegular):
		return Kept, nil
	case err != nil:
		return Unrestored, err
	case content == f.original:
		return Restored, nil
	case content != f.updated():
		return Kept, nil
	}
	writeErr := write(f.Path, []byte(f.original), mode)
	content, _, err = read(f.Path)
	switch {
	case err == nil && content == f.original:
		return Restored, nil
	case writeErr != nil || err != nil:
		return Unrestored, errors.Join(writeErr, err)
	}
	return Kept, nil
}
