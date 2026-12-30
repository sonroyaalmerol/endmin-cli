// Package fspath resolves paths through links and says whether one lies within
// another, so that tools stay inside the directories they were given.
package fspath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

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
	return !SkipPath(path) && notPseudo(path)
}

func ReadableBelow(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return !SkipPath(relative) && (notPseudo(path) || !notPseudo(root))
}

func notPseudo(path string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(path))
	for _, root := range pseudoRoots {
		if cleaned == root || strings.HasPrefix(cleaned, root+"/") {
			return false
		}
	}
	return true
}

func ExpandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") && !strings.HasPrefix(path, `~\`) {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, strings.TrimLeft(path[1:], `/\`))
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

// Same reports whether a and b name one folder or file, as Within compares
// them.
func Same(a, b string) bool {
	return pathKey(a) == pathKey(b)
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

const maxNearest = 40

// NearestFmt says what Nearest found: the directory, then its entries.
const NearestFmt = "The closest directory that exists is %s, with: %s"

// Nearest finds the closest directory above a missing path that exists and
// that within allows, and lists its entries. It returns no names when there is
// none, or nothing in it.
func Nearest(path string, within func(string) bool) (dir, names string) {
	for dir = filepath.Dir(path); within(dir); dir = filepath.Dir(dir) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || len(entries) == 0 {
			return "", ""
		}
		shown := make([]string, 0, min(len(entries), maxNearest)+1)
		for _, entry := range entries[:min(len(entries), maxNearest)] {
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			shown = append(shown, name)
		}
		if more := len(entries) - maxNearest; more > 0 {
			shown = append(shown, fmt.Sprintf("and %d more", more))
		}
		return dir, strings.Join(shown, ", ")
	}
	return "", ""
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
