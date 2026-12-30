package cold

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"math"
	"os"
	"path/filepath"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	dirPerm  = 0o700
	filePerm = 0o600

	vectorsDirName = "vectors"

	shardMagic       = "EVEC"
	dimsAt           = len(shardMagic)
	countAt          = dimsAt + 4
	scaleAt          = countAt + 4
	minAt            = scaleAt + 4
	shardHeaderBytes = minAt + 4
	checksumBytes    = crc32.Size

	quantSteps  = math.MaxUint8
	quantOffset = -math.MinInt8
)

var (
	ErrBadShard   = errors.New("cold: vector shard does not match its checksum or header")
	ErrDimensions = errors.New("cold: vectors have different dimensions")
	ErrNotFinite  = errors.New("cold: vector holds a value that is not finite")

	castagnoli = crc32.MakeTable(crc32.Castagnoli)
)

type VectorShard struct {
	Dims  int
	Count int

	scale  float32
	min    float32
	values []byte
}

func encodeShard(vectors [][]float32) ([]byte, error) {
	if len(vectors) == 0 || len(vectors[0]) == 0 {
		return nil, fmt.Errorf("%w: there is nothing to store", ErrDimensions)
	}
	dims := len(vectors[0])
	low, high := vectors[0][0], vectors[0][0]
	for _, vector := range vectors {
		if len(vector) != dims {
			return nil, fmt.Errorf("%w: %d and %d", ErrDimensions, dims, len(vector))
		}
		for _, value := range vector {
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
				return nil, ErrNotFinite
			}
			low, high = min(low, value), max(high, value)
		}
	}
	scale := float32((float64(high) - float64(low)) / quantSteps)
	if scale == 0 {
		scale = 1
	}
	encoded := make([]byte, 0, shardHeaderBytes+len(vectors)*dims+checksumBytes)
	encoded = append(encoded, shardMagic...)
	encoded = binary.BigEndian.AppendUint32(encoded, uint32(dims))
	encoded = binary.BigEndian.AppendUint32(encoded, uint32(len(vectors)))
	encoded = binary.BigEndian.AppendUint32(encoded, math.Float32bits(scale))
	encoded = binary.BigEndian.AppendUint32(encoded, math.Float32bits(low))
	for _, vector := range vectors {
		for _, value := range vector {
			level := min(quantSteps, math.Round((float64(value)-float64(low))/float64(scale)))
			encoded = append(encoded, byte(int8(int(level)-quantOffset)))
		}
	}
	return binary.BigEndian.AppendUint32(encoded, crc32.Checksum(encoded, castagnoli)), nil
}

func WriteVectorShard(storageDir string, vectors [][]float32) (name string, err error) {
	encoded, err := encodeShard(vectors)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(storageDir, vectorsDirName)
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return "", fmt.Errorf("cold: create %s: %w", dir, err)
	}
	name, file, err := createNext(dir, func(seq int) string { return fmt.Sprintf("vec-%06d.bin", seq) })
	if err != nil {
		return "", err
	}
	_, err = file.Write(encoded)
	if err == nil {
		err = fileio.Sync(file)
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return "", errors.Join(fmt.Errorf("cold: write %s: %w", name, err), os.Remove(file.Name()))
	}
	return name, fileio.SyncDir(dir)
}

func createNext(dir string, name func(seq int) string) (string, *os.File, error) {
	for seq := 1; ; seq++ {
		candidate := name(seq)
		file, err := os.OpenFile(filepath.Join(dir, candidate), os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return candidate, file, err
	}
}

func shardPath(storageDir, name string) string {
	return filepath.Join(storageDir, vectorsDirName, name)
}

func LoadVectorShard(storageDir, name string) (*VectorShard, error) {
	encoded, err := os.ReadFile(shardPath(storageDir, name))
	if err != nil {
		return nil, err
	}
	if len(encoded) < shardHeaderBytes+checksumBytes || string(encoded[:dimsAt]) != shardMagic {
		return nil, fmt.Errorf("%w: %s", ErrBadShard, name)
	}
	body := encoded[:len(encoded)-checksumBytes]
	if crc32.Checksum(body, castagnoli) != binary.BigEndian.Uint32(encoded[len(body):]) {
		return nil, fmt.Errorf("%w: %s", ErrBadShard, name)
	}
	shard := &VectorShard{
		Dims:   int(binary.BigEndian.Uint32(body[dimsAt:])),
		Count:  int(binary.BigEndian.Uint32(body[countAt:])),
		scale:  math.Float32frombits(binary.BigEndian.Uint32(body[scaleAt:])),
		min:    math.Float32frombits(binary.BigEndian.Uint32(body[minAt:])),
		values: body[shardHeaderBytes:],
	}
	if shard.Dims <= 0 || len(shard.values)%shard.Dims != 0 || len(shard.values)/shard.Dims != shard.Count {
		return nil, fmt.Errorf("%w: %s", ErrBadShard, name)
	}
	return shard, nil
}

func (s *VectorShard) value(quantized byte) float64 {
	return float64(s.min) + float64(s.scale)*float64(int(int8(quantized))+quantOffset)
}

func (s *VectorShard) Cosine(query []float32, row int) (float64, error) {
	if len(query) != s.Dims {
		return 0, fmt.Errorf("%w: the query has %d, the shard %d", ErrDimensions, len(query), s.Dims)
	}
	if row < 0 || row >= s.Count {
		return 0, fmt.Errorf("%w: no row %d among %d", ErrBadShard, row, s.Count)
	}
	var dot, queryNorm, rowNorm float64
	for i, quantized := range s.values[row*s.Dims : (row+1)*s.Dims] {
		a, b := float64(query[i]), s.value(quantized)
		dot += a * b
		queryNorm += a * a
		rowNorm += b * b
	}
	if queryNorm == 0 || rowNorm == 0 {
		return 0, nil
	}
	return dot / math.Sqrt(queryNorm*rowNorm), nil
}
