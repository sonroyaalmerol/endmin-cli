package migrate

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
)

const (
	freshSuffix   = ".jsonl"
	sealingSuffix = ".sealing"
	mergedSuffix  = ".merged"
	partSuffix    = ".part"
	gzipSuffix    = ".gz"

	partMagic      = "EMPART01"
	partSizeBytes  = 4
	partFooterSize = partSizeBytes + len(partMagic)
	decimal        = 10

	journalSuffix = freshSuffix
	metaFile      = "meta.cbor"
	eventsFile    = "events.cbor"
)

var ErrCorrupt = errors.New("migrate: corrupt legacy part")

type partIndex struct {
	Source string `json:"source"`
	Blocks []struct {
		Offset int64 `json:"offset"`
		Size   int   `json:"size"`
	} `json:"blocks"`
}

type Session struct {
	ID    string
	Lines [][]byte
}

type Run struct {
	ID     string
	Meta   []byte
	Events []byte
}

func ReadLegacyPartlog(dir string, fn func(line []byte) error) error {
	_, err := walkPartlog(dir, fn)
	return err
}

func ReadLegacySessions(dir string, fn func(id string, lines [][]byte) error) error {
	journals, err := sessionJournals(dir)
	if err != nil {
		return err
	}
	_, err = walkSessions(journals, func(s Session) error { return fn(s.ID, s.Lines) })
	return err
}

func ReadLegacyRuns(dir string, fn func(id string, metaRaw []byte, eventsRaw []byte) error) error {
	_, err := walkRuns(dir, func(r Run) error { return fn(r.ID, r.Meta, r.Events) })
	return err
}

func HasLegacyPartlog(dir string) (bool, error) {
	days, err := partlogDays(dir)
	return len(days) > 0, err
}

func HasLegacyRuns(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		for _, name := range []string{metaFile, metaFile + gzipSuffix, eventsFile, eventsFile + gzipSuffix} {
			_, err := os.Stat(filepath.Join(dir, entry.Name(), name))
			if err == nil {
				return true, nil
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
	}
	return false, nil
}

func partlogDays(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var days []string
	for _, entry := range entries {
		day, _, _ := strings.Cut(entry.Name(), ".")
		if _, err := time.Parse(time.DateOnly, day); err == nil && !slices.Contains(days, day) {
			days = append(days, day)
		}
	}
	return days, nil
}

func walkPartlog(dir string, fn func(line []byte) error) (files []string, err error) {
	days, err := partlogDays(dir)
	if err != nil {
		return nil, err
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderLowmem(true))
	if err != nil {
		return nil, err
	}
	defer decoder.Close()
	for _, day := range days {
		stem := filepath.Join(dir, day)
		if err := readDay(stem, decoder, fn); err != nil {
			return nil, err
		}
		files = append(files, stem+partSuffix, stem+sealingSuffix, stem+mergedSuffix, stem+freshSuffix)
	}
	return files, nil
}

func readDay(stem string, decoder *zstd.Decoder, fn func(line []byte) error) error {
	sealed, err := readPart(stem+partSuffix, decoder, fn)
	if err != nil {
		return err
	}
	info, err := os.Stat(stem + sealingSuffix)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && sealed != strconv.FormatInt(info.Size(), decimal)+"-"+strconv.FormatInt(info.ModTime().UnixNano(), decimal) {
		if err := eachLine(stem+sealingSuffix, fn); err != nil {
			return err
		}
	}
	return eachLine(stem+freshSuffix, fn)
}

func readPart(path string, decoder *zstd.Decoder, fn func(line []byte) error) (source string, err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer base.JoinErr(&err, file.Close)
	index, end, err := readPartIndex(file, decoder)
	if err != nil {
		return "", err
	}
	var packed, raw []byte
	for _, block := range index.Blocks {
		if block.Offset < 0 || block.Size < 0 || block.Offset > end-int64(block.Size) {
			return "", fmt.Errorf("%w: %s: block outside the file", ErrCorrupt, path)
		}
		packed = slices.Grow(packed[:0], block.Size)[:block.Size]
		if _, err := file.ReadAt(packed, block.Offset); err != nil {
			return "", err
		}
		if raw, err = decoder.DecodeAll(packed, raw[:0]); err != nil {
			return "", errors.Join(fmt.Errorf("%w: %s", ErrCorrupt, path), err)
		}
		for line := range bytes.Lines(raw) {
			if err := fn(bytes.TrimSuffix(line, []byte("\n"))); err != nil {
				return "", err
			}
		}
	}
	return index.Source, nil
}

func readPartIndex(file *os.File, decoder *zstd.Decoder) (index partIndex, indexStart int64, err error) {
	corrupt := func(cause error) (partIndex, int64, error) {
		return partIndex{}, 0, errors.Join(fmt.Errorf("%w: %s", ErrCorrupt, file.Name()), cause)
	}
	info, err := file.Stat()
	if err != nil {
		return partIndex{}, 0, err
	}
	end := info.Size() - int64(partFooterSize)
	if end < 0 {
		return corrupt(nil)
	}
	footer := make([]byte, partFooterSize)
	if _, err := file.ReadAt(footer, end); err != nil {
		return partIndex{}, 0, err
	}
	size := int64(binary.BigEndian.Uint32(footer))
	if string(footer[partSizeBytes:]) != partMagic || size > end {
		return corrupt(nil)
	}
	packed := make([]byte, size)
	if _, err := file.ReadAt(packed, end-size); err != nil {
		return partIndex{}, 0, err
	}
	data, err := decoder.DecodeAll(packed, nil)
	if err != nil {
		return corrupt(err)
	}
	if err := json.Unmarshal(data, &index); err != nil {
		return corrupt(err)
	}
	return index, end - size, nil
}

func eachLine(path string, fn func(line []byte) error) (err error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, file.Close)
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, math.MaxInt)
	for lines.Scan() {
		if len(lines.Bytes()) == 0 {
			continue
		}
		if err := fn(lines.Bytes()); err != nil {
			return err
		}
	}
	return lines.Err()
}

func sessionJournals(dir string) ([]string, error) {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var journals []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		plain := strings.TrimSuffix(path, gzipSuffix)
		if !entry.IsDir() && strings.HasSuffix(plain, journalSuffix) {
			journals = append(journals, plain)
		}
		return nil
	})
	slices.Sort(journals)
	return slices.Compact(journals), err
}

func walkSessions(journals []string, fn func(Session) error) (files []string, err error) {
	for _, journal := range journals {
		data, err := readPlainOrPacked(journal)
		if err != nil {
			return nil, err
		}
		var lines [][]byte
		for line := range bytes.Lines(data) {
			text, whole := bytes.CutSuffix(line, []byte("\n"))
			if whole && len(bytes.TrimSpace(text)) > 0 {
				lines = append(lines, text)
			}
		}
		if len(lines) == 0 {
			continue
		}
		id := strings.TrimSuffix(filepath.Base(journal), journalSuffix)
		if _, suffix, found := strings.Cut(id, "_"); found {
			id = suffix
		}
		if err := fn(Session{ID: id, Lines: lines}); err != nil {
			return nil, err
		}
		files = append(files, journal, journal+gzipSuffix)
	}
	return files, nil
}

func walkRuns(dir string, fn func(Run) error) (files []string, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		meta := filepath.Join(dir, entry.Name(), metaFile)
		events := filepath.Join(dir, entry.Name(), eventsFile)
		run := Run{ID: entry.Name()}
		if run.Meta, err = readPlainOrPacked(meta); err != nil {
			return nil, err
		}
		if run.Events, err = readPlainOrPacked(events); err != nil {
			return nil, err
		}
		if run.Meta == nil && run.Events == nil {
			continue
		}
		if err := fn(run); err != nil {
			return nil, err
		}
		files = append(files, meta, meta+gzipSuffix, events, events+gzipSuffix)
	}
	return files, nil
}

func readPlainOrPacked(path string) (_ []byte, err error) {
	data, err := os.ReadFile(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return data, err
	}
	file, err := os.Open(path + gzipSuffix)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer base.JoinErr(&err, file.Close)
	unpacked, err := gzip.NewReader(file)
	if err != nil {
		return nil, fmt.Errorf("migrate: %s: %w", file.Name(), err)
	}
	return io.ReadAll(unpacked)
}
