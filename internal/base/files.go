package base

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// WriteFileAtomic installs data at path through a synced temporary file and
// renames it into place. internal/spec's writeAtomic mirrors it because spec
// keeps to the standard library.
func WriteFileAtomic(path string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	f, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return err
	}
	stagingPath := f.Name()
	defer func() {
		if err != nil && stagingPath != "" {
			err = errors.Join(err, os.Remove(stagingPath))
		}
	}()
	if _, err = f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Sync(); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = chmodFile(f, perm); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = ReplaceFile(stagingPath, path); err != nil {
		return err
	}
	stagingPath = ""
	if err = SyncDir(dir); err != nil {
		return err
	}
	return nil
}

// IsBinary reports whether sample has a NUL byte in its first 8 KiB.
func IsBinary(sample []byte) bool {
	if len(sample) > 8<<10 {
		sample = sample[:8<<10]
	}
	return bytes.IndexByte(sample, 0) >= 0
}

var secretPartRe = regexp.MustCompile(`(?i)^(?:node_modules|vendor|secrets?|credentials?|private[-_]?keys?)(?:[._-]|$)`)

var pseudoRoots = []string{"/proc", "/sys", "/dev", "/run"}

func SkipPathPart(part string) bool {
	return strings.HasPrefix(part, ".") || secretPartRe.MatchString(part)
}

func SkipPath(path string) bool {
	for part := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		if part == "" {
			continue
		}
		if SkipPathPart(part) {
			return true
		}
	}
	return false
}

func OutsideReadable(path string) bool {
	if SkipPath(path) {
		return false
	}
	cleaned := filepath.ToSlash(filepath.Clean(path))
	for _, root := range pseudoRoots {
		if cleaned == root || strings.HasPrefix(cleaned, root+"/") {
			return false
		}
	}
	return true
}

func ResolveExisting(path string) (string, error) {
	return resolve(path, false)
}

func ResolveLenient(path string) string {
	resolved, err := resolve(path, true)
	if err != nil {
		return path
	}
	return resolved
}

// ResolveUnder resolves path as ResolveExisting does, or ResolveLenient with
// lenient, when root is already resolved: a path below root is looked at only
// from root on, one Lstat per part of it below root instead of a walk from
// "/". When a part below root is a link or is missing, it resolves path in
// full, as those do.
func ResolveUnder(root, path string, lenient bool) (string, error) {
	path = filepath.Clean(path)
	if root == "" || !filepath.IsAbs(path) || runtime.GOOS == "windows" || !Within(root, path) {
		return resolve(path, lenient)
	}
	for i := len(root) + 1; i <= len(path); i++ {
		if i < len(path) && !os.IsPathSeparator(path[i]) {
			continue
		}
		info, err := os.Lstat(path[:i])
		if err != nil || info.Mode()&fs.ModeSymlink != 0 {
			return resolve(path, lenient)
		}
	}
	return path, nil
}

// maxLinks bounds the links a path may pass through, as the kernel does.
const maxLinks = 40

func resolve(path string, lenient bool) (string, error) {
	suffix := ""
	current := path
	links := 0
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			if suffix == "" {
				return resolved, nil
			}
			if !lenient {
				info, statErr := os.Stat(resolved)
				if statErr != nil || !info.IsDir() {
					return "", &fs.PathError{Op: "stat", Path: path, Err: errors.New("not a directory")}
				}
			}
			return filepath.Join(resolved, suffix), nil
		}
		if !lenient && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		// A link to a place that is not there still leads there: what is
		// written through it lands at its target.
		if target, ok := linkTarget(current); ok && links < maxLinks {
			links++
			current = target
			continue
		}
		parent := filepath.Dir(current)
		if parent == current {
			if links == 0 {
				return path, nil
			}
			return filepath.Join(current, suffix), nil
		}
		suffix = filepath.Join(filepath.Base(current), suffix)
		current = parent
	}
}

// linkTarget is where the link at path points, as an absolute path.
func linkTarget(path string) (string, bool) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return "", false
	}
	target, err := os.Readlink(path)
	if err != nil || target == "" {
		return "", false
	}
	target = filepath.FromSlash(target)
	switch {
	case filepath.IsAbs(target):
	case filepath.VolumeName(target) == "" && os.IsPathSeparator(target[0]):
		// On Windows, \etc is on the drive of the link.
		target = filepath.VolumeName(path) + target
	default:
		target = filepath.Join(filepath.Dir(path), target)
	}
	return filepath.Clean(target), true
}

// Within reports whether path is root or lives below it. The comparison honours
// the host filesystem: on Windows, where paths are case-insensitive and may use
// either separator, both sides are folded before filepath.Rel is asked.
func Within(root, path string) bool {
	root = pathKey(root)
	path = pathKey(path)
	// Two clean absolute paths need no Rel, which allocates: one is in the
	// other exactly when it has the other as a prefix ending at a separator.
	if filepath.IsAbs(root) && filepath.IsAbs(path) {
		if !strings.HasPrefix(path, root) {
			return false
		}
		return len(path) == len(root) || os.IsPathSeparator(path[len(root)]) || os.IsPathSeparator(root[len(root)-1])
	}
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if filepath.IsAbs(relative) {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// Rel is the slash-separated path of path below root. It reports ("", true)
// when path is root itself, and "", false when the volumes differ or path is
// outside root.
func Rel(root, path string) (string, bool) {
	root = filepath.Clean(root)
	path = filepath.Clean(path)
	if filepath.VolumeName(root) != filepath.VolumeName(path) {
		return "", false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	if filepath.IsAbs(rel) {
		return "", false
	}
	if rel == "." {
		return "", true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// pathKey normalises a path for comparison. filepath.Clean already resolves the
// separator, and Windows additionally needs a case fold because `C:\Temp` and
// `c:\temp` name the same directory there.
func pathKey(path string) string {
	cleaned := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(filepath.Clean(ResolveLenient(cleaned)))
	}
	return cleaned
}

func Cwd(explicit string) (string, error) {
	dir := explicit
	if dir == "" {
		current, err := os.Getwd()
		if err != nil {
			return "", err
		}
		dir = current
	}
	return filepath.Abs(dir)
}

func NormalizeDirs(groups ...[]string) []string {
	total := 0
	for _, group := range groups {
		total += len(group)
	}
	seen := make(map[string]bool, total)
	out := make([]string, 0, total)
	for _, group := range groups {
		for _, dir := range group {
			trimmed := strings.TrimSpace(dir)
			if trimmed == "" {
				continue
			}
			abs, err := filepath.Abs(trimmed)
			if err != nil {
				continue
			}
			key := pathKey(abs)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, abs)
		}
	}
	return out
}

type rule struct {
	base     string
	pattern  string
	negate   bool
	dirOnly  bool
	anchored bool
}

type IgnoreMatcher struct {
	root     string
	exclude  []rule
	cache    map[string][]rule
	combined map[string][]rule
	dirs     map[string]bool
}

func NewIgnoreMatcher(root string) *IgnoreMatcher {
	matcher := &IgnoreMatcher{
		root:     root,
		cache:    make(map[string][]rule),
		combined: make(map[string][]rule),
		dirs:     make(map[string]bool),
	}
	if data, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude")); err == nil {
		matcher.exclude = parseRules(data, "")
	}
	return matcher
}

func (m *IgnoreMatcher) Ignored(rel string, isDir bool) bool {
	rel = clean(rel)
	if rel == "" {
		return false
	}
	parts := strings.Split(rel, "/")
	if slices.Contains(parts, ".git") {
		return true
	}
	for i := 1; i < len(parts); i++ {
		ancestor := strings.Join(parts[:i], "/")
		if m.dirIgnored(ancestor) {
			return true
		}
	}
	return m.ignoredFor(rel, isDir)
}

func (m *IgnoreMatcher) dirIgnored(rel string) bool {
	if ignored, ok := m.dirs[rel]; ok {
		return ignored
	}
	ignored := m.ignoredFor(rel, true)
	m.dirs[rel] = ignored
	return ignored
}

func (m *IgnoreMatcher) ignoredFor(rel string, isDir bool) bool {
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	rules := m.rulesForDir(dir)
	ignored := false
	for _, item := range rules {
		if item.matches(rel, isDir) {
			ignored = !item.negate
		}
	}
	return ignored
}

func (m *IgnoreMatcher) rulesForDir(dir string) []rule {
	if rules, ok := m.combined[dir]; ok {
		return rules
	}
	rules := make([]rule, 0, len(m.exclude)+8)
	rules = append(rules, m.exclude...)
	for _, current := range sourceDirs(dir) {
		rules = append(rules, m.rulesFor(current)...)
	}
	m.combined[dir] = rules
	return rules
}

func sourceDirs(dir string) []string {
	dirs := []string{""}
	if dir == "" {
		return dirs
	}
	parts := strings.Split(dir, "/")
	current := ""
	for _, part := range parts {
		if part == "" {
			continue
		}
		if current == "" {
			current = part
		} else {
			current += "/" + part
		}
		dirs = append(dirs, current)
	}
	return dirs
}

func (m *IgnoreMatcher) rulesFor(dir string) []rule {
	if rules, ok := m.cache[dir]; ok {
		return rules
	}
	target := filepath.Join(m.root, filepath.FromSlash(dir), ".gitignore")
	data, err := os.ReadFile(target)
	if err != nil {
		m.cache[dir] = nil
		return nil
	}
	rules := parseRules(data, dir)
	m.cache[dir] = rules
	return rules
}

func MatchIgnore(pattern, rel string) bool {
	item, ok := parseRule(pattern, "")
	if !ok {
		return false
	}
	item.negate = false
	return item.matches(clean(rel), true)
}

func clean(rel string) string {
	rel = filepath.ToSlash(rel)
	rel = strings.TrimPrefix(rel, "./")
	rel = strings.Trim(rel, "/")
	if rel == "." {
		return ""
	}
	return rel
}

func parseRules(data []byte, base string) []rule {
	rules := make([]rule, 0, 8)
	reader := bufio.NewReader(strings.NewReader(string(data)))
	for {
		line, err := reader.ReadString('\n')
		if line != "" {
			if item, ok := parseRule(trimLine(line), base); ok {
				rules = append(rules, item)
			}
		}
		if err != nil {
			break
		}
	}
	return rules
}

func trimLine(line string) string {
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	for len(line) > 0 && line[len(line)-1] == ' ' {
		backslashes := 0
		for i := len(line) - 2; i >= 0 && line[i] == '\\'; i-- {
			backslashes++
		}
		if backslashes%2 == 1 {
			break
		}
		line = line[:len(line)-1]
	}
	return line
}

func parseRule(line, base string) (rule, bool) {
	item := rule{base: base}
	if line == "" {
		return item, false
	}
	if strings.HasPrefix(line, `\#`) {
		line = line[1:]
	} else if strings.HasPrefix(line, "#") {
		return item, false
	}
	if strings.HasPrefix(line, `\!`) {
		line = line[1:]
	} else if strings.HasPrefix(line, "!") {
		item.negate = true
		line = line[1:]
	}
	if line == "" {
		return item, false
	}
	if strings.HasSuffix(line, "/") {
		item.dirOnly = true
		line = strings.TrimRight(line, "/")
	}
	if line == "" {
		return item, false
	}
	if strings.HasPrefix(line, "/") {
		item.anchored = true
		line = strings.TrimLeft(line, "/")
	}
	if line == "" {
		return item, false
	}
	if strings.Contains(line, "/") {
		item.anchored = true
	}
	item.pattern = line
	return item, true
}

func (r rule) matches(rel string, isDir bool) bool {
	rel = clean(rel)
	if rel == "" {
		return false
	}
	if r.base != "" {
		if rel == r.base || !strings.HasPrefix(rel, r.base+"/") {
			return false
		}
		rel = rel[len(r.base)+1:]
	}
	if rel == "" {
		return false
	}
	if !r.anchored {
		parts := strings.Split(rel, "/")
		for i, part := range parts {
			if matchSegment(r.pattern, part) {
				if !r.dirOnly || i < len(parts)-1 || isDir {
					return true
				}
			}
		}
		return false
	}
	parts := strings.Split(rel, "/")
	if matchGlob(r.pattern, rel) {
		if !r.dirOnly || isDir {
			return true
		}
	}
	for i := 1; i < len(parts); i++ {
		prefix := strings.Join(parts[:i], "/")
		if matchGlob(r.pattern, prefix) {
			return true
		}
	}
	return false
}

func matchGlob(pattern, rel string) bool {
	patternParts := strings.Split(pattern, "/")
	relParts := strings.Split(rel, "/")
	var walk func(int, int) bool
	walk = func(pi, ri int) bool {
		if pi == len(patternParts) {
			return ri == len(relParts)
		}
		part := patternParts[pi]
		if part == "**" {
			if pi == len(patternParts)-1 {
				return ri < len(relParts)
			}
			for i := ri; i <= len(relParts); i++ {
				if walk(pi+1, i) {
					return true
				}
			}
			return false
		}
		if ri >= len(relParts) {
			return false
		}
		if !matchSegment(part, relParts[ri]) {
			return false
		}
		return walk(pi+1, ri+1)
	}
	return walk(0, 0)
}

func matchSegment(pattern, segment string) bool {
	pattern = strings.ReplaceAll(pattern, "[!", "[^")
	matched, err := path.Match(pattern, segment)
	if err != nil {
		return false
	}
	return matched
}

const (
	MaxPooledBuffer  = 4 << 20
	MaxPooledBuffers = 16
	MaxRetainedBytes = 8 << 20
)

type BufferPool struct {
	mu       sync.Mutex
	free     []*bytes.Buffer
	retained int
}

var Buffers BufferPool

func (p *BufferPool) Get() *bytes.Buffer {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.free)
	if n == 0 {
		return new(bytes.Buffer)
	}
	buf := p.free[n-1]
	p.free[n-1] = nil
	p.free = p.free[:n-1]
	p.retained -= buf.Cap()
	return buf
}

func (p *BufferPool) Put(buf *bytes.Buffer) {
	if buf == nil || buf.Cap() > MaxPooledBuffer {
		return
	}
	buf.Reset()
	p.mu.Lock()
	if len(p.free) < MaxPooledBuffers && p.retained+buf.Cap() <= MaxRetainedBytes {
		p.free = append(p.free, buf)
		p.retained += buf.Cap()
	}
	p.mu.Unlock()
}

func (p *BufferPool) Stats() (retainedBytes, buffers int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.retained, len(p.free)
}

func (p *BufferPool) Drain() {
	p.mu.Lock()
	p.free = nil
	p.retained = 0
	p.mu.Unlock()
}
