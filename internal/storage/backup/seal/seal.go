// Package seal encrypts and authenticates what a backup repository stores, as
// restic does: AES-256-CTR with Poly1305-AES, under keys derived by scrypt.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	//lint:ignore SA1019 restic authenticates with Poly1305-AES, and a repository must stay readable by it.
	"golang.org/x/crypto/poly1305"
	"golang.org/x/crypto/scrypt"
)

const (
	ivSize   = aes.BlockSize
	macSize  = poly1305.TagSize
	Overhead = ivSize + macSize
	SaltSize = 64
)

// The scrypt parameters of new keys: 64 MiB of memory, a fraction of a
// second.
const (
	ScryptN = 1 << 16
	ScryptR = 8
	ScryptP = 1
	// OpenScryptN is for a key without a password, which has nothing to guess.
	OpenScryptN = 1 << 10
)

var errAuth = errors.New("the data does not match its authentication code: a wrong password, or damaged data")

// Key is a pair of keys for AES-256 and Poly1305-AES.
type Key struct {
	MAC     macKey `json:"mac"`
	Encrypt []byte `json:"encrypt"`

	// The ciphers, made once.
	once      sync.Once
	encrypt   cipher.Block
	authorise cipher.Block
	cipherErr error
}

func (k *Key) ciphers() (cipher.Block, cipher.Block, error) {
	k.once.Do(func() {
		if k.encrypt, k.cipherErr = aes.NewCipher(k.Encrypt); k.cipherErr == nil {
			k.authorise, k.cipherErr = aes.NewCipher(k.MAC.K)
		}
	})
	return k.encrypt, k.authorise, k.cipherErr
}

type macKey struct {
	K []byte `json:"k"`
	R []byte `json:"r"`
}

func NewKey() (*Key, error) {
	raw := make([]byte, 64)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	return keyFrom(raw), nil
}

// keyFrom splits 64 bytes as restic does: the key of AES, then that of the
// MAC.
func keyFrom(raw []byte) *Key {
	return &Key{Encrypt: raw[:32], MAC: macKey{K: raw[32:48], R: raw[48:64]}}
}

func (k *Key) Valid() bool {
	return len(k.Encrypt) == 32 && len(k.MAC.K) == 16 && len(k.MAC.R) == 16
}

func Derive(password string, salt []byte, n, r, p int) (*Key, error) {
	raw, err := scrypt.Key([]byte(password), salt, n, r, p, 64)
	if err != nil {
		return nil, err
	}
	return keyFrom(raw), nil
}

// oneTimeKeys hold the key of one MAC; it would escape to the heap for each.
var oneTimeKeys = sync.Pool{New: func() any { return new([32]byte) }}

func (k *Key) mac(nonce, data []byte) [16]byte {
	one := oneTimeKeys.Get().(*[32]byte)
	defer oneTimeKeys.Put(one)
	_, block, err := k.ciphers()
	if err != nil {
		panic(err) // the lengths were checked
	}
	block.Encrypt(one[16:], nonce)
	copy(one[:16], k.MAC.R)
	var tag [16]byte
	poly1305.Sum(&tag, data, one)
	return tag
}

// Seal appends IV || ciphertext || MAC of plaintext to dst.
func (k *Key) Seal(dst, plaintext []byte) ([]byte, error) {
	start := len(dst)
	dst = slices.Grow(dst, Overhead+len(plaintext))[:start+ivSize+len(plaintext)]
	nonce := dst[start : start+ivSize]
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	block, _, err := k.ciphers()
	if err != nil {
		return nil, err
	}
	out := dst[start+ivSize:]
	cipher.NewCTR(block, nonce).XORKeyStream(out, plaintext)
	tag := k.mac(nonce, out)
	return append(dst, tag[:]...), nil
}

// OpenInPlace checks IV || ciphertext || MAC and decrypts it where it is;
// the plaintext shares sealed's memory.
func (k *Key) OpenInPlace(sealed []byte) ([]byte, error) {
	if len(sealed) < Overhead {
		return nil, errors.New("the data is too short to be encrypted")
	}
	nonce, data, tag := sealed[:ivSize], sealed[ivSize:len(sealed)-macSize], sealed[len(sealed)-macSize:]
	want := k.mac(nonce, data)
	if !hmacEqual(want[:], tag) {
		return nil, errAuth
	}
	block, _, err := k.ciphers()
	if err != nil {
		return nil, err
	}
	cipher.NewCTR(block, nonce).XORKeyStream(data, data)
	return data, nil
}

// Open checks and decrypts IV || ciphertext || MAC.
func (k *Key) Open(sealed []byte) ([]byte, error) {
	if len(sealed) < Overhead {
		return nil, errors.New("the data is too short to be encrypted")
	}
	nonce, data, tag := sealed[:ivSize], sealed[ivSize:len(sealed)-macSize], sealed[len(sealed)-macSize:]
	want := k.mac(nonce, data)
	if !hmacEqual(want[:], tag) {
		return nil, errAuth
	}
	block, _, err := k.ciphers()
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(data))
	cipher.NewCTR(block, nonce).XORKeyStream(plain, data)
	return plain, nil
}

func hmacEqual(a, b []byte) bool {
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return len(a) == len(b) && diff == 0
}

func (k *Key) Marshal() ([]byte, error) { return json.Marshal(k) }
