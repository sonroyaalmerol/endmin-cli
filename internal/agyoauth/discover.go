package agyoauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
)

const (
	scanChunk   = 1 << 20
	scanOverlap = 64
	maxScanSize = 512 << 20
	maxSecrets  = 3
)

var (
	consumerClientIDHash = "bf00c418024ba6bf606ccdc37120976e41bc429dd1d46ecf16a729aa532626ea"
	consumerSecretHashes = []string{
		"1d2f041093fd95aa8995a038c711d50a7960da09a505381c09a745d6ad0ecc60",
		"23d89fc5fbce73ed5b9e0cf0ca786bd0eb1bcdff8f65d03dc022d299ad2234b6",
	}
	secretPattern = regexp.MustCompile(`GOCSPX-[A-Za-z0-9_-]{28}`)
)

type Source struct {
	clientID string
	secret   string
	agyPath  string

	once   sync.Once
	creds  Credentials
	err    error
	static bool
}

func NewSource(clientID, clientSecret, agyPath string) *Source {
	return &Source{
		clientID: strings.TrimSpace(clientID),
		secret:   strings.TrimSpace(clientSecret),
		agyPath:  strings.TrimSpace(agyPath),
	}
}

func NewStaticSource(creds Credentials) *Source {
	return &Source{creds: creds, static: true}
}

func (s *Source) Credentials() (Credentials, error) {
	if s == nil {
		return Credentials{}, ErrUnavailable
	}
	s.once.Do(func() {
		if s.static {
			return
		}
		s.creds, s.err = s.resolve()
	})
	if s.err != nil {
		return Credentials{}, s.err
	}
	return s.creds, nil
}

func (s *Source) resolve() (Credentials, error) {
	clientID := strings.TrimSpace(s.clientID)
	if clientID == "" {
		clientID = ConsumerClientID
	}
	if secret := strings.TrimSpace(s.secret); secret != "" {
		return Credentials{ClientID: clientID, Secrets: []string{secret}}, nil
	}
	path := strings.TrimSpace(s.agyPath)
	if path == "" {
		found, err := exec.LookPath("agy")
		if err != nil {
			return Credentials{}, ErrUnavailable
		}
		path = found
	}
	secrets, err := discover(clientID, resolveWrapper(path))
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{ClientID: clientID, Secrets: secrets}, nil
}

const (
	maxWrapperHops  = 3
	maxWrapperBytes = 4096
)

func resolveWrapper(path string) string {
	current := path
	for range maxWrapperHops {
		target := wrapperTarget(current)
		if target == "" || target == current {
			return current
		}
		info, err := os.Stat(target)
		if err != nil || !info.Mode().IsRegular() {
			return current
		}
		current = target
	}
	return current
}

func wrapperTarget(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	head := make([]byte, maxWrapperBytes)
	n, readErr := io.ReadFull(file, head)
	if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
		n = 0
	}
	if file.Close() != nil || n < 2 || !bytes.HasPrefix(head[:n], []byte("#!")) {
		return ""
	}
	for line := range strings.SplitSeq(string(head[:n]), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "exec" {
			continue
		}
		for _, field := range fields[1:] {
			if strings.HasPrefix(field, "-") {
				continue
			}
			candidate := strings.Trim(field, `"'`)
			if candidate == "" || strings.ContainsAny(candidate, "$`") {
				return ""
			}
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(filepath.Dir(path), candidate)
			}
			return filepath.Clean(candidate)
		}
		return ""
	}
	return ""
}

type secretCandidate struct {
	value  string
	offset int64
	known  bool
}

func discover(clientID, path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() > maxScanSize {
		if closeErr := file.Close(); closeErr != nil {
			return nil, ErrUnavailable
		}
		return nil, ErrUnavailable
	}
	byValue, idOffsets, scanErr := scanFile(file, clientID)
	closeErr := file.Close()
	if scanErr != nil || closeErr != nil {
		return nil, ErrUnavailable
	}
	if len(byValue) == 0 {
		return nil, ErrUnavailable
	}
	candidates := make([]secretCandidate, 0, len(byValue))
	for _, candidate := range byValue {
		candidates = append(candidates, candidate)
	}
	offsets := make([]int64, 0, len(idOffsets))
	for offset := range idOffsets {
		offsets = append(offsets, offset)
	}
	preferKnown := sha256Hex(clientID) == consumerClientIDHash
	return rankSecrets(candidates, offsets, preferKnown, maxSecrets), nil
}

func scanFile(file *os.File, clientID string) (map[string]secretCandidate, map[int64]struct{}, error) {
	id := []byte(clientID)
	if len(id) == 0 {
		return nil, nil, ErrUnavailable
	}
	idOffsets := make(map[int64]struct{})
	byValue := make(map[string]secretCandidate)
	chunk := make([]byte, scanChunk)
	var carry []byte
	var base int64
	for {
		n, readErr := file.Read(chunk)
		if n > 0 {
			window := chunk[:n]
			windowBase := base
			if len(carry) > 0 {
				combined := make([]byte, 0, len(carry)+n)
				combined = append(combined, carry...)
				combined = append(combined, window...)
				window = combined
				windowBase = base - int64(len(carry))
			}
			scanWindow(window, windowBase, id, idOffsets, byValue)
			if n > scanOverlap {
				carry = append(carry[:0], chunk[n-scanOverlap:n]...)
			} else {
				carry = append(carry[:0], chunk[:n]...)
			}
			base += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, nil, ErrUnavailable
		}
	}
	return byValue, idOffsets, nil
}

func scanWindow(window []byte, base int64, id []byte, idOffsets map[int64]struct{}, byValue map[string]secretCandidate) {
	for start := 0; start < len(window); {
		index := bytes.Index(window[start:], id)
		if index < 0 {
			break
		}
		idOffsets[base+int64(start+index)] = struct{}{}
		start += index + 1
	}
	for _, match := range secretPattern.FindAllIndex(window, -1) {
		value := string(window[match[0]:match[1]])
		offset := base + int64(match[0])
		if previous, ok := byValue[value]; ok {
			if offset < previous.offset {
				previous.offset = offset
				byValue[value] = previous
			}
			continue
		}
		byValue[value] = secretCandidate{value: value, offset: offset, known: isKnownSecret(value)}
	}
}

func rankSecrets(candidates []secretCandidate, idOffsets []int64, preferKnown bool, limit int) []string {
	ordered := make([]secretCandidate, len(candidates))
	copy(ordered, candidates)
	sort.SliceStable(ordered, func(i, j int) bool {
		if preferKnown && ordered[i].known != ordered[j].known {
			return ordered[i].known
		}
		left := distance(ordered[i].offset, idOffsets)
		right := distance(ordered[j].offset, idOffsets)
		if left != right {
			return left < right
		}
		return ordered[i].offset < ordered[j].offset
	})
	if limit > 0 && len(ordered) > limit {
		ordered = ordered[:limit]
	}
	values := make([]string, 0, len(ordered))
	for _, candidate := range ordered {
		values = append(values, candidate.value)
	}
	return values
}

func distance(offset int64, idOffsets []int64) int64 {
	if len(idOffsets) == 0 {
		return offset
	}
	var best int64 = -1
	for _, id := range idOffsets {
		delta := offset - id
		if delta < 0 {
			delta = -delta
		}
		if best < 0 || delta < best {
			best = delta
		}
	}
	return best
}

func isKnownSecret(value string) bool {
	hash := sha256Hex(value)
	return slices.Contains(consumerSecretHashes, hash)
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
