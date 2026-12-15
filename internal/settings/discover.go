package settings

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

type AgySource struct {
	clientID string
	secret   string
	agyPath  string

	once   sync.Once
	creds  AgyCredentials
	err    error
	static bool
}

func NewAgySource(clientID, clientSecret, agyPath string) *AgySource {
	return &AgySource{
		clientID: strings.TrimSpace(clientID),
		secret:   strings.TrimSpace(clientSecret),
		agyPath:  strings.TrimSpace(agyPath),
	}
}

func NewAgyStaticSource(creds AgyCredentials) *AgySource {
	return &AgySource{creds: creds, static: true}
}

func (s *AgySource) Credentials() (AgyCredentials, error) {
	if s == nil {
		return AgyCredentials{}, ErrAgyUnavailable
	}
	s.once.Do(func() {
		if s.static {
			return
		}
		s.creds, s.err = s.resolve()
	})
	if s.err != nil {
		return AgyCredentials{}, s.err
	}
	return s.creds, nil
}

func (s *AgySource) resolve() (AgyCredentials, error) {
	clientID := strings.TrimSpace(s.clientID)
	if clientID == "" {
		clientID = AgyConsumerClientID
	}
	if secret := strings.TrimSpace(s.secret); secret != "" {
		return AgyCredentials{ClientID: clientID, Secrets: []string{secret}}, nil
	}
	path := strings.TrimSpace(s.agyPath)
	if path == "" {
		found, err := exec.LookPath("agy")
		if err != nil {
			return AgyCredentials{}, ErrAgyUnavailable
		}
		path = found
	}
	secrets, err := discover(clientID, resolveWrapper(path))
	if err != nil {
		return AgyCredentials{}, err
	}
	return AgyCredentials{ClientID: clientID, Secrets: secrets}, nil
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
	closeErr := file.Close()
	if closeErr != nil || n < 2 {
		return ""
	}
	content := string(head[:n])
	return shimTarget(path, content)
}

// shimTarget resolves the real binary a launcher shim points at. Shell wrappers
// use a `#!` shebang, Windows `.cmd`/`.bat` shims use `%~dp0` for their own
// directory, and PowerShell `.ps1` shims use `$PSScriptRoot`. Anything that
// builds a path from an unresolved variable is rejected so the caller keeps
// scanning the shim itself.
func shimTarget(path, content string) string {
	if target := shebangTarget(path, content); target != "" {
		return target
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cmd", ".bat":
		return cmdShimTarget(path, content)
	case ".ps1":
		return powershellShimTarget(path, content)
	}
	return ""
}

// shebangTarget resolves the `exec` line of a POSIX shell wrapper.
func shebangTarget(path, content string) string {
	if !strings.HasPrefix(content, "#!") {
		return ""
	}
	for line := range strings.SplitSeq(content, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "exec" {
			continue
		}
		for _, field := range fields[1:] {
			if strings.HasPrefix(field, "-") {
				continue
			}
			return resolveShimPath(path, field)
		}
		return ""
	}
	return ""
}

// cmdShimTarget resolves the target of a `.cmd` or `.bat` launcher. npm, pnpm,
// yarn and pip all generate shims of the form
// `"%~dp0\node.exe" "%~dp0\node_modules\...\agy.cjs"`, so the first quoted
// token that resolves under the shim directory wins.
func cmdShimTarget(path, content string) string {
	dir := filepath.Dir(path)
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "@echo") || strings.HasPrefix(line, "rem ") || strings.HasPrefix(line, "::") {
			continue
		}
		line = strings.TrimPrefix(strings.TrimPrefix(line, "@"), "call ")
		for _, token := range shimTokens(line) {
			token = strings.ReplaceAll(token, "%~dpn0", filepath.Join(dir, strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))))
			token = strings.ReplaceAll(token, "%~dp0", dir+string(filepath.Separator))
			token = strings.TrimPrefix(token, "start ")
			if !looksLikeShimPath(token) {
				continue
			}
			target := resolveShimPath(path, token)
			if target != "" && isExecutableTarget(target) {
				return target
			}
		}
	}
	return ""
}

// powershellShimTarget resolves the target of a `.ps1` launcher, which points at
// its payload with `$PSScriptRoot` and `& "..."`-style invocations.
func powershellShimTarget(path, content string) string {
	dir := filepath.Dir(path)
	for line := range strings.SplitSeq(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for _, token := range shimTokens(line) {
			token = strings.ReplaceAll(token, "$PSScriptRoot", dir)
			token = strings.ReplaceAll(token, "${PSScriptRoot}", dir)
			token = strings.TrimPrefix(token, "&")
			if !looksLikeShimPath(token) {
				continue
			}
			target := resolveShimPath(path, token)
			if target != "" && isExecutableTarget(target) {
				return target
			}
		}
	}
	return ""
}

// shimTokens returns the quoted and bare tokens of a shim line, dropping the
// PowerShell call operator and cmd.exe redirection noise.
func shimTokens(line string) []string {
	tokens := make([]string, 0, 8)
	token := make([]byte, 0, 64)
	var quote byte
	started := false
	flush := func() {
		if started {
			tokens = append(tokens, string(token))
			token = token[:0]
			started = false
		}
	}
	for index := 0; index < len(line); index++ {
		ch := line[index]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
				continue
			}
			token = append(token, ch)
		case ch == '"' || ch == '\'':
			quote = ch
			started = true
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '&' || ch == ',' || ch == '(' || ch == ')':
			flush()
		default:
			token = append(token, ch)
			started = true
		}
	}
	flush()
	return tokens
}

// looksLikeShimPath reports whether a token is worth resolving: it must look
// like a path or carry an executable extension.
func looksLikeShimPath(token string) bool {
	if token == "" || strings.ContainsAny(token, "$`") && !strings.Contains(token, "$PSScriptRoot") {
		return false
	}
	if strings.HasPrefix(token, "-") {
		return false
	}
	if strings.ContainsAny(token, `/\`) {
		return true
	}
	switch strings.ToLower(filepath.Ext(token)) {
	case ".exe", ".cmd", ".bat", ".ps1":
		return true
	}
	return false
}

// isExecutableTarget reports whether the resolved shim target is an existing
// regular file.
func isExecutableTarget(target string) bool {
	info, err := os.Stat(target)
	return err == nil && info.Mode().IsRegular()
}

// resolveShimPath cleans a shim token into an absolute path, expanding the
// leading `.` and `~` forms the launchers emit.
func resolveShimPath(path, token string) string {
	candidate := strings.Trim(token, `"'`)
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || strings.ContainsAny(candidate, "$`") && !strings.Contains(candidate, "$PSScriptRoot") {
		return ""
	}
	// Shims mix separators: a `.cmd` shim always writes `\`, while the token may
	// have been produced by joining with the host separator. Normalize the
	// Windows form first so resolution works on any host.
	candidate = filepath.FromSlash(strings.ReplaceAll(candidate, `\`, "/"))
	candidate = strings.TrimPrefix(candidate, "."+string(filepath.Separator))
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(filepath.Dir(path), candidate)
	}
	return filepath.Clean(candidate)
}

type secretCandidate struct {
	value  string
	offset int64
	known  bool
}

func discover(clientID, path string) ([]string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrAgyUnavailable
	}
	info, statErr := file.Stat()
	if statErr != nil || !info.Mode().IsRegular() || info.Size() > maxScanSize {
		if closeErr := file.Close(); closeErr != nil {
			return nil, ErrAgyUnavailable
		}
		return nil, ErrAgyUnavailable
	}
	byValue, idOffsets, scanErr := scanFile(file, clientID)
	closeErr := file.Close()
	if scanErr != nil || closeErr != nil {
		return nil, ErrAgyUnavailable
	}
	if len(byValue) == 0 {
		return nil, ErrAgyUnavailable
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
		return nil, nil, ErrAgyUnavailable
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
			return nil, nil, ErrAgyUnavailable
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
