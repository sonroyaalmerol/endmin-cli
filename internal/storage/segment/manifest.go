package segment

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	currentName       = "CURRENT"
	manifestPrefix    = "MANIFEST-"
	retainedManifests = 8
	checksumBytes     = crc32.Size
	numberBase        = 10
	numberBits        = 64
)

type Segment struct {
	ID        uint64 `json:"id"`
	Watermark int64  `json:"watermark"`
	Digest    []byte `json:"digest"`
}

type Manifest struct {
	Number   uint64    `json:"number"`
	Segments []Segment `json:"segments"`
}

func (m Manifest) tail() Segment {
	if len(m.Segments) == 0 {
		return Segment{}
	}
	return m.Segments[len(m.Segments)-1]
}

func manifestName(number uint64) string {
	return fmt.Sprintf("%s%06d", manifestPrefix, number)
}

func loadManifest(dir string, number uint64) (Manifest, error) {
	name := manifestName(number)
	encoded, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return Manifest{}, err
	}
	if len(encoded) < checksumBytes {
		return Manifest{}, fmt.Errorf("%w: %s is cut off", ErrCorrupt, name)
	}
	body, trailer := encoded[:len(encoded)-checksumBytes], encoded[len(encoded)-checksumBytes:]
	if crc32.Checksum(body, castagnoli) != binary.BigEndian.Uint32(trailer) {
		return Manifest{}, fmt.Errorf("%w: %s", ErrCorrupt, name)
	}
	var manifest Manifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		return Manifest{}, fmt.Errorf("segment: decode %s: %w", name, err)
	}
	return manifest, nil
}

func currentNumber(dir string) (uint64, error) {
	current, err := fileio.ReadFile(filepath.Join(dir, currentName))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	digits, ok := strings.CutPrefix(string(current), manifestPrefix)
	number, err := strconv.ParseUint(digits, numberBase, numberBits)
	if !ok || err != nil || number == 0 {
		return 0, fmt.Errorf("%w: %s names %q", ErrCorrupt, currentName, current)
	}
	return number, nil
}

func followCurrent(current func() (uint64, error), load func(uint64) (Manifest, error)) (Manifest, error) {
	number, err := current()
	if err != nil || number == 0 {
		return Manifest{}, err
	}
	for {
		manifest, err := load(number)
		if !errors.Is(err, fs.ErrNotExist) {
			return manifest, err
		}
		newer, currentErr := current()
		if currentErr != nil {
			return Manifest{}, currentErr
		}
		if newer <= number {
			return Manifest{}, err
		}
		number = newer
	}
}

func loadCurrent(dir string) (Manifest, error) {
	return followCurrent(
		func() (uint64, error) { return currentNumber(dir) },
		func(number uint64) (Manifest, error) { return loadManifest(dir, number) })
}

func publishManifest(dir string, manifest Manifest) (uint64, error) {
	manifest.Number++
	body, err := json.Marshal(manifest)
	if err != nil {
		return 0, err
	}
	if manifest.Number > retainedManifests {
		expired := filepath.Join(dir, manifestName(manifest.Number-retainedManifests))
		if err := os.Remove(expired); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	name := manifestName(manifest.Number)
	sealed := binary.BigEndian.AppendUint32(body, crc32.Checksum(body, castagnoli))
	if err := fileio.WriteAtomic(filepath.Join(dir, name), sealed, filePerm); err != nil {
		return 0, fmt.Errorf("segment: write %s: %w", name, err)
	}
	if err := fileio.WriteAtomic(filepath.Join(dir, currentName), []byte(name), filePerm); err != nil {
		return 0, fmt.Errorf("segment: write %s: %w", currentName, err)
	}
	return manifest.Number, nil
}
