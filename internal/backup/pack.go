package backup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"

	"fmt"
	"slices"

	"github.com/restic/chunker"
)

// BlobType is what a blob holds.
type BlobType uint8

const (
	DataBlob BlobType = iota
	TreeBlob
)

func (t BlobType) String() string {
	if t == TreeBlob {
		return "tree"
	}
	return "data"
}

func (t BlobType) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

func (t *BlobType) UnmarshalText(text []byte) error {
	switch string(text) {
	case "data":
		*t = DataBlob
	case "tree":
		*t = TreeBlob
	default:
		return fmt.Errorf("%q is not a blob type", text)
	}
	return nil
}

// targetPackSize is when a pack is written: restic's default.
const targetPackSize = 16 << 20

// blobAt is where a blob is.
type blobAt struct {
	pack         ID
	kind         BlobType
	offset       uint32
	length       uint32
	uncompressed uint32 // zero when it is not compressed
}

// packer fills one pack file.
type packer struct {
	data  []byte
	blobs []indexBlob
}

// packedBlobs are the blobs of a pack that was written.
type packedBlobs struct {
	ID    ID          `json:"id"`
	Blobs []indexBlob `json:"blobs"`
}

type indexBlob struct {
	ID           ID       `json:"id"`
	Type         BlobType `json:"type"`
	Offset       uint32   `json:"offset"`
	Length       uint32   `json:"length"`
	Uncompressed uint32   `json:"uncompressed_length,omitempty"`
}

// has says whether the repository holds a blob, or is about to.
func (r *Repository) has(id ID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.index[id]
	if ok {
		return true
	}
	for _, p := range r.packing {
		if p != nil && slices.ContainsFunc(p.blobs, func(b indexBlob) bool { return b.ID == id }) {
			return true
		}
	}
	return false
}

// saveBlob stores a blob unless the repository has it, and says whether it
// was new. The blob is compressed into a buffer that is kept, and sealed
// straight into the pack, so that plain is never copied.
func (r *Repository) saveBlob(ctx context.Context, kind BlobType, plain []byte) (ID, bool, error) {
	id := hash(plain)
	if r.has(id) {
		return id, false, nil
	}
	r.mu.Lock()
	data, uncompressed := plain, uint32(0)
	if r.cfg.Version >= 2 {
		r.scratch = r.encoder.EncodeAll(plain, r.scratch[:0])
		if len(r.scratch) < len(plain) {
			data, uncompressed = r.scratch, uint32(len(plain))
		}
	}
	p := r.packing[kind]
	if p == nil {
		spare := r.spare[kind]
		if spare == nil && kind == DataBlob {
			// A pack ends with the blob that fills it, which may be as large as
			// a chunk. Trees are few and small, and grow their pack.
			spare = make([]byte, 0, targetPackSize+chunker.MaxSize+2*overhead)
		}
		p = &packer{data: spare[:0]}
		r.packing[kind] = p
	}
	start := len(p.data)
	sealed, err := r.key.seal(p.data, data)
	if err != nil {
		r.mu.Unlock()
		return id, false, err
	}
	p.data = sealed
	p.blobs = append(p.blobs, indexBlob{ID: id, Type: kind, Offset: uint32(start), Length: uint32(len(sealed) - start), Uncompressed: uncompressed})
	full := len(p.data) >= targetPackSize
	if full {
		r.packing[kind] = nil
	}
	r.mu.Unlock()
	if full {
		return id, true, r.writePack(ctx, kind, p)
	}
	return id, true, nil
}

// addSealed puts a blob that is sealed already into a pack.
func (r *Repository) addSealed(ctx context.Context, blob indexBlob, sealed []byte) error {
	r.mu.Lock()
	p := r.packing[blob.Type]
	if p == nil {
		p = &packer{data: r.spare[blob.Type][:0]}
		r.packing[blob.Type] = p
	}
	blob.Offset = uint32(len(p.data))
	p.data = append(p.data, sealed...)
	p.blobs = append(p.blobs, blob)
	full := len(p.data) >= targetPackSize
	if full {
		r.packing[blob.Type] = nil
	}
	r.mu.Unlock()
	if full {
		return r.writePack(ctx, blob.Type, p)
	}
	return nil
}

// writePack writes the blobs, then the encrypted header and its length.
func (r *Repository) writePack(ctx context.Context, kind BlobType, p *packer) error {
	header := make([]byte, 0, len(p.blobs)*(1+4+4+len(ID{})))
	for _, blob := range p.blobs {
		kind := byte(blob.Type)
		if blob.Uncompressed != 0 {
			kind |= 2
		}
		header = append(header, kind)
		header = binary.LittleEndian.AppendUint32(header, blob.Length)
		if blob.Uncompressed != 0 {
			header = binary.LittleEndian.AppendUint32(header, blob.Uncompressed)
		}
		header = append(header, blob.ID[:]...)
	}
	sealed, err := r.key.seal(nil, header)
	if err != nil {
		return err
	}
	p.data = append(p.data, sealed...)
	p.data = binary.LittleEndian.AppendUint32(p.data, uint32(len(sealed)))
	id := hash(p.data)
	if err := r.write(ctx, r.fileName(dataDir, id), p.data); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// The pack is on disk; its memory takes the next one.
	r.spare[kind] = p.data[:0]
	for _, blob := range p.blobs {
		r.index[blob.ID] = blobAt{pack: id, kind: blob.Type, offset: blob.Offset, length: blob.Length, uncompressed: blob.Uncompressed}
	}
	r.written = append(r.written, packedBlobs{ID: id, Blobs: p.blobs})
	return nil
}

// flush writes the packs that are not full yet, and an index of all packs
// written since the last.
func (r *Repository) flush(ctx context.Context) error {
	if err := r.flushPacks(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	written := r.written
	r.written = nil
	r.mu.Unlock()
	if len(written) == 0 {
		return nil
	}
	_, err := r.saveJSON(ctx, indexDir, indexFile{Packs: written})
	return err
}

// flushPacks writes the packs that are not full yet.
func (r *Repository) flushPacks(ctx context.Context) error {
	r.mu.Lock()
	pending := r.packing
	r.packing = [2]*packer{}
	r.mu.Unlock()
	for kind, p := range pending {
		if p != nil && len(p.blobs) > 0 {
			if err := r.writePack(ctx, BlobType(kind), p); err != nil {
				return err
			}
		}
	}
	return nil
}

type indexFile struct {
	Supersedes []ID          `json:"supersedes,omitempty"`
	Packs      []packedBlobs `json:"packs"`
}

// loadIndex reads every index file.
func (r *Repository) loadIndex(ctx context.Context) error {
	ids, err := r.list(indexDir)
	if err != nil {
		return err
	}
	index := map[ID]blobAt{}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		var file indexFile
		if err := r.loadJSON(indexDir, id, &file); err != nil {
			return err
		}
		for _, pack := range file.Packs {
			for _, blob := range pack.Blobs {
				index[blob.ID] = blobAt{pack: pack.ID, kind: blob.Type, offset: blob.Offset, length: blob.Length, uncompressed: blob.Uncompressed}
			}
		}
	}
	r.mu.Lock()
	r.index = index
	r.mu.Unlock()
	return nil
}

// loadBlob reads, checks and returns a blob.
func (r *Repository) loadBlob(id ID) ([]byte, error) {
	reader := blobReader{repo: r}
	plain, err := reader.load(id)
	// The reader's buffers are its own; a caller keeps the blob.
	return bytes.Clone(plain), errors.Join(err, reader.close())
}

// blobReader reads blobs one after the other into buffers it keeps, with the
// pack it read last still open: a file's blobs are mostly in one pack.
type blobReader struct {
	repo   *Repository
	pack   ID
	file   File
	sealed []byte
	plain  []byte
}

// load returns a blob; it is valid until the next call.
func (b *blobReader) load(id ID) ([]byte, error) {
	b.repo.mu.Lock()
	at, ok := b.repo.index[id]
	b.repo.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("blob %s is in no index", id.Short())
	}
	if b.file == nil || b.pack != at.pack {
		if err := b.close(); err != nil {
			return nil, err
		}
		file, err := b.repo.fs.Open(b.repo.fileName(dataDir, at.pack))
		if err != nil {
			return nil, fmt.Errorf("blob %s: %w", id.Short(), err)
		}
		b.file, b.pack = file, at.pack
	}
	b.sealed = slices.Grow(b.sealed[:0], int(at.length))[:at.length]
	if _, err := b.file.ReadAt(b.sealed, int64(at.offset)); err != nil {
		return nil, fmt.Errorf("blob %s: %w", id.Short(), err)
	}
	plain, err := b.repo.key.openInPlace(b.sealed)
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", id.Short(), err)
	}
	if at.uncompressed != 0 {
		if b.plain, err = b.repo.decoder.DecodeAll(plain, b.plain[:0]); err != nil {
			return nil, fmt.Errorf("blob %s: %w", id.Short(), err)
		}
		plain = b.plain
	}
	if hash(plain) != id {
		return nil, fmt.Errorf("blob %s is damaged: its content does not match its ID", id.Short())
	}
	return plain, nil
}

func (b *blobReader) close() error {
	if b.file == nil {
		return nil
	}
	err := b.file.Close()
	b.file = nil
	return err
}

func (r *Repository) openBlob(id ID, at blobAt, sealed []byte) ([]byte, error) {
	plain, err := r.key.open(sealed)
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", id.Short(), err)
	}
	if at.uncompressed != 0 {
		if plain, err = r.decoder.DecodeAll(plain, make([]byte, 0, at.uncompressed)); err != nil {
			return nil, fmt.Errorf("blob %s: %w", id.Short(), err)
		}
	}
	if hash(plain) != id {
		return nil, fmt.Errorf("blob %s is damaged: its content does not match its ID", id.Short())
	}
	return plain, nil
}
