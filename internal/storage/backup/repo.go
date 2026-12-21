package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os/user"
	"path"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/restic/chunker"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/seal"
)

// ID is the SHA-256 of what a file or blob holds.
type ID [32]byte

func (id ID) String() string { return hex.EncodeToString(id[:]) }

// Short is how people see an ID.
func (id ID) Short() string { return id.String()[:8] }

func ParseID(text string) (ID, error) {
	var id ID
	raw, err := hex.DecodeString(text)
	if err != nil || len(raw) != len(id) {
		return id, fmt.Errorf("%q is not an ID", text)
	}
	copy(id[:], raw)
	return id, nil
}

func hash(data []byte) ID { return sha256.Sum256(data) }

// The kinds of files in a repository, by their folders.
const (
	keysDir      = "keys"
	dataDir      = "data"
	indexDir     = "index"
	snapshotsDir = "snapshots"
	locksDir     = "locks"
	tmpDir       = "tmp"
	configFile   = "config"
)

const version = 2

// config is the file config of a repository.
type config struct {
	Version    int         `json:"version"`
	ID         string      `json:"id"`
	Polynomial chunker.Pol `json:"chunker_polynomial"`
}

// keyFile is a file in keys/, which holds the master key under one password.
type keyFile struct {
	Created  time.Time `json:"created"`
	Username string    `json:"username"`
	Hostname string    `json:"hostname"`
	KDF      string    `json:"kdf"`
	N        int       `json:"N"`
	R        int       `json:"r"`
	P        int       `json:"p"`
	Salt     []byte    `json:"salt"`
	Data     []byte    `json:"data"`
}

// Repository is an open repository.
type Repository struct {
	fs   filesystem.FS
	root string
	key  *seal.Key
	cfg  config

	encoder *zstd.Encoder
	decoder *zstd.Decoder

	mu    sync.Mutex
	index map[ID]blobAt
	// packs that are being filled, by blob type.
	packing [2]*packer
	// spare is the memory of the packs written last, for the next ones.
	spare   [2][]byte
	scratch []byte
	written []packedBlobs
	// pending are the blobs in packs not yet written.
	pending map[ID]struct{}

	// reading guards trees, the reader of tree blobs.
	reading sync.Mutex
	trees   blobReader
}

// ErrNoRepository says that there is none at a place.
var ErrNoRepository = errors.New("there is no repository here")

// ErrPassword says that no key of the repository opens with the password.
var ErrPassword = errors.New("the password does not open this repository")

func (r *Repository) at(parts ...string) string {
	return path.Join(append([]string{r.root}, parts...)...)
}

func (r *Repository) fileName(dir string, id ID) string {
	if dir == dataDir {
		return r.at(dir, id.String()[:2], id.String())
	}
	return r.at(dir, id.String())
}

func newRepository(fsys filesystem.FS, root string) (*Repository, error) {
	encoder, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderCRC(false), zstd.WithWindowSize(512*1024), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(64<<20), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	return &Repository{fs: fsys, root: path.Clean(root), encoder: encoder, decoder: decoder, index: map[ID]blobAt{}, pending: map[ID]struct{}{}}, nil
}

// Exists says whether a repository is at root.
func Exists(fsys filesystem.FS, root string) (bool, error) {
	_, err := fsys.Lstat(path.Join(root, configFile))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Init makes a repository at root, which must not hold one yet.
func Init(ctx context.Context, fsys filesystem.FS, root, password string) (*Repository, error) {
	if exists, err := Exists(fsys, root); err != nil || exists {
		if err == nil {
			err = fmt.Errorf("%s already holds a repository", root)
		}
		return nil, err
	}
	r, err := newRepository(fsys, root)
	if err != nil {
		return nil, err
	}
	if r.key, err = seal.NewKey(); err != nil {
		return nil, err
	}
	pol, err := chunker.RandomPolynomial()
	if err != nil {
		return nil, err
	}
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return nil, err
	}
	r.cfg = config{Version: version, ID: hex.EncodeToString(id), Polynomial: pol}
	for _, dir := range []string{keysDir, indexDir, snapshotsDir, locksDir, tmpDir} {
		if err := fsys.MkdirAll(r.at(dir)); err != nil {
			return nil, err
		}
	}
	for i := range 256 {
		if err := fsys.MkdirAll(r.at(dataDir, fmt.Sprintf("%02x", i))); err != nil {
			return nil, err
		}
	}
	if err := r.addKey(ctx, password); err != nil {
		return nil, err
	}
	plain, err := json.Marshal(r.cfg)
	if err != nil {
		return nil, err
	}
	sealed, err := r.key.Seal(nil, plain)
	if err != nil {
		return nil, err
	}
	return r, r.write(ctx, r.at(configFile), sealed)
}

func (r *Repository) addKey(ctx context.Context, password string) error {
	salt := make([]byte, seal.SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	n := seal.ScryptN
	if password == "" {
		n = seal.OpenScryptN
	}
	derived, err := seal.Derive(password, salt, n, seal.ScryptR, seal.ScryptP)
	if err != nil {
		return err
	}
	master, err := r.key.Marshal()
	if err != nil {
		return err
	}
	sealed, err := derived.Seal(nil, master)
	if err != nil {
		return err
	}
	file := keyFile{Created: time.Now(), Hostname: r.fs.Host(), KDF: "scrypt", N: n, R: seal.ScryptR, P: seal.ScryptP, Salt: salt, Data: sealed}
	if current, err := user.Current(); err == nil {
		file.Username = current.Username
	}
	data, err := json.Marshal(file)
	if err != nil {
		return err
	}
	return r.write(ctx, r.fileName(keysDir, hash(data)), data)
}

// Open opens the repository at root with password.
func Open(ctx context.Context, fsys filesystem.FS, root, password string) (*Repository, error) {
	r, err := newRepository(fsys, root)
	if err != nil {
		return nil, err
	}
	sealedConfig, err := r.read(r.at(configFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", ErrNoRepository, root)
	}
	if err != nil {
		return nil, err
	}
	keys, err := r.list(keysDir)
	if err != nil {
		return nil, err
	}
	for _, id := range keys {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if r.key, err = r.tryKey(id, password); err == nil {
			break
		}
	}
	if r.key == nil {
		return nil, ErrPassword
	}
	plain, err := r.key.Open(sealedConfig)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(plain, &r.cfg); err != nil {
		return nil, fmt.Errorf("the config of the repository: %w", err)
	}
	if r.cfg.Version != 1 && r.cfg.Version != version {
		return nil, fmt.Errorf("the repository has format version %d, which this program does not know", r.cfg.Version)
	}
	return r, nil
}

func (r *Repository) tryKey(id ID, password string) (*seal.Key, error) {
	data, err := r.read(r.fileName(keysDir, id))
	if err != nil {
		return nil, err
	}
	var file keyFile
	if err := json.Unmarshal(data, &file); err != nil || file.KDF != "scrypt" {
		return nil, fmt.Errorf("key %s cannot be read", id.Short())
	}
	derived, err := seal.Derive(password, file.Salt, file.N, file.R, file.P)
	if err != nil {
		return nil, err
	}
	plain, err := derived.Open(file.Data)
	if err != nil {
		return nil, err
	}
	master := &seal.Key{}
	if err := json.Unmarshal(plain, master); err != nil || !master.Valid() {
		return nil, fmt.Errorf("key %s holds no valid master key", id.Short())
	}
	return master, nil
}

// ID names the repository.
func (r *Repository) ID() string { return r.cfg.ID }

func (r *Repository) read(name string) ([]byte, error) {
	file, err := r.fs.Open(name)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(file)
	return data, errors.Join(err, file.Close())
}

// write puts data at name, through a file in tmp/ so that nobody ever reads
// half of it.
func (r *Repository) write(ctx context.Context, name string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.fs.MkdirAll(path.Dir(name)); err != nil {
		return err
	}
	if err := r.fs.MkdirAll(r.at(tmpDir)); err != nil {
		return err
	}
	suffix := make([]byte, 16)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	temporary := r.at(tmpDir, hex.EncodeToString(suffix))
	file, err := r.fs.Create(temporary)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(err, file.Close(), r.fs.Remove(temporary))
	}
	if err := file.Close(); err != nil {
		return errors.Join(err, r.fs.Remove(temporary))
	}
	if err := r.fs.Rename(temporary, name); err != nil {
		return errors.Join(err, r.fs.Remove(temporary))
	}
	return nil
}

// list returns the IDs of the files in a folder of the repository.
func (r *Repository) list(dir string) ([]ID, error) {
	folders := []string{r.at(dir)}
	if dir == dataDir {
		entries, err := r.fs.ReadDir(r.at(dir))
		if err != nil {
			return nil, err
		}
		folders = folders[:0]
		for _, entry := range entries {
			if entry.IsDir() {
				folders = append(folders, r.at(dir, entry.Name()))
			}
		}
	}
	var ids []ID
	for _, folder := range folders {
		entries, err := r.fs.ReadDir(folder)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			// Other files, such as those of a copy that went wrong, are no part
			// of the repository.
			if id, err := ParseID(entry.Name()); err == nil && entry.Mode().IsRegular() {
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

// saveJSON writes a document to a folder as restic writes unpacked files.
func (r *Repository) saveJSON(ctx context.Context, dir string, document any) (ID, error) {
	plain, err := json.Marshal(document)
	if err != nil {
		return ID{}, err
	}
	if r.cfg.Version >= 2 {
		plain = r.encoder.EncodeAll(plain, []byte{2})
	}
	sealed, err := r.key.Seal(nil, plain)
	if err != nil {
		return ID{}, err
	}
	id := hash(sealed)
	return id, r.write(ctx, r.fileName(dir, id), sealed)
}

// loadJSON reads a file that saveJSON or restic wrote.
func (r *Repository) loadJSON(dir string, id ID, document any) error {
	sealed, err := r.read(r.fileName(dir, id))
	if err != nil {
		return err
	}
	if hash(sealed) != id {
		return fmt.Errorf("%s/%s is damaged: its content does not match its name", dir, id.Short())
	}
	plain, err := r.key.Open(sealed)
	if err != nil {
		return fmt.Errorf("%s/%s: %w", dir, id.Short(), err)
	}
	if r.cfg.Version >= 2 && len(plain) > 0 && plain[0] != '{' && plain[0] != '[' {
		if plain[0] != 2 {
			return fmt.Errorf("%s/%s has an encoding this program does not know", dir, id.Short())
		}
		if plain, err = r.decoder.DecodeAll(plain[1:], nil); err != nil {
			return err
		}
	}
	return json.NewDecoder(bytes.NewReader(plain)).Decode(document)
}

// Close frees what the repository holds.
func (r *Repository) Close() error {
	r.reading.Lock()
	readerErr := r.trees.close()
	r.reading.Unlock()
	r.decoder.Close()
	return errors.Join(readerErr, r.encoder.Close())
}
