package pathguard_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/pathguard"
)

// symlink creates link -> target, skipping the test when the host cannot create
// the link. Windows needs Developer Mode or the SeCreateSymbolicLinkPrivilege,
// so an unprivileged CI runner genuinely cannot exercise the symlink path.
func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestResolveExisting(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	symlink(t, real, link)
	file := filepath.Join(real, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolvedReal, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "existing directory", path: real, want: resolvedReal},
		{name: "missing leaf", path: filepath.Join(real, "missing.txt"), want: filepath.Join(resolvedReal, "missing.txt")},
		{name: "missing nested leaf", path: filepath.Join(real, "a", "b.txt"), want: filepath.Join(resolvedReal, "a", "b.txt")},
		{name: "symlink resolved", path: link, want: resolvedReal},
		{name: "symlink with missing leaf", path: filepath.Join(link, "missing.txt"), want: filepath.Join(resolvedReal, "missing.txt")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := pathguard.ResolveExisting(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Fatalf("resolved = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveExistingKeepsUnresolvableRoot(t *testing.T) {
	path := string(filepath.Separator) + "endmin-cli-pathguard-missing"
	got, err := pathguard.ResolveExisting(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got == "" {
		t.Fatal("resolved path is empty")
	}
}

func TestResolveLenientWalksUpOnNonNotExistErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(file, "child")
	if _, err := pathguard.ResolveExisting(nested); err == nil {
		t.Fatal("ResolveExisting resolved a path through a regular file")
	}
	resolvedFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pathguard.ResolveLenient(nested), filepath.Join(resolvedFile, "child"); got != want {
		t.Fatalf("lenient = %q, want %q", got, want)
	}
}

func TestResolveLenientMatchesResolveExisting(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "a", "b.txt")
	resolved, err := pathguard.ResolveExisting(missing)
	if err != nil {
		t.Fatal(err)
	}
	if got := pathguard.ResolveLenient(missing); got != resolved {
		t.Fatalf("lenient = %q, want %q", got, resolved)
	}
	unresolvable := string(filepath.Separator) + "endmin-cli-pathguard-missing"
	if got := pathguard.ResolveLenient(unresolvable); got != unresolvable {
		t.Fatalf("lenient = %q, want %q", got, unresolvable)
	}
}

func TestWithin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "same", path: root, want: true},
		{name: "child", path: filepath.Join(root, "child"), want: true},
		{name: "nested", path: filepath.Join(root, "a", "b"), want: true},
		{name: "parent", path: filepath.Dir(root), want: false},
		{name: "sibling", path: root + "-sibling", want: false},
		{name: "escape", path: filepath.Join(root, "..", "outside"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pathguard.Within(root, tt.path); got != tt.want {
				t.Fatalf("within(%q, %q) = %v, want %v", root, tt.path, got, tt.want)
			}
		})
	}
}

func TestWithinRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "escape")
	symlink(t, outside, link)
	resolved, err := pathguard.ResolveExisting(filepath.Join(link, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if pathguard.Within(root, resolved) {
		t.Fatalf("resolved %q is within %q", resolved, root)
	}
	resolvedLink, err := pathguard.ResolveExisting(link)
	if err != nil {
		t.Fatal(err)
	}
	if pathguard.Within(root, resolvedLink) {
		t.Fatalf("resolved %q is within %q", resolvedLink, root)
	}
}

func TestCwd(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got, err := pathguard.Cwd("")
	if err != nil {
		t.Fatal(err)
	}
	if got != wd {
		t.Fatalf("cwd = %q, want %q", got, wd)
	}
	got, err = pathguard.Cwd(".")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(got) || got != wd {
		t.Fatalf("cwd = %q, want %q", got, wd)
	}
}

func TestNormalizeDirs(t *testing.T) {
	root := t.TempDir()
	one := filepath.Join(root, "one")
	two := filepath.Join(root, "two")
	tests := []struct {
		name   string
		groups [][]string
		want   []string
	}{
		{name: "empty", groups: nil, want: []string{}},
		{name: "trims and skips blanks", groups: [][]string{{" " + one + " ", "", "  "}}, want: []string{one}},
		{name: "dedupes across groups", groups: [][]string{{one, two}, {one}}, want: []string{one, two}},
		{name: "keeps order", groups: [][]string{{two}, {one}}, want: []string{two, one}},
		{name: "relative to absolute", groups: [][]string{{"."}}, want: []string{mustAbs(t, ".")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pathguard.NormalizeDirs(tt.groups...)
			if len(got) != len(tt.want) {
				t.Fatalf("dirs = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("dirs = %v, want %v", got, tt.want)
				}
			}
		})
	}
}

// TestWithinAndNormalizeDirsAreCaseInsensitiveOnWindows pins the Windows-only
// behaviour: NTFS compares path components case-insensitively, so `C:\Work` and
// `c:\work` name the same directory and must not be treated as distinct roots.
func TestWithinAndNormalizeDirsAreCaseInsensitiveOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("case-insensitive path comparison is Windows only")
	}
	root := filepath.Join(t.TempDir(), "Root")
	if !pathguard.Within(root, filepath.Join(root, "Child")) {
		t.Fatalf("a child of %q was rejected", root)
	}
	if !pathguard.Within(strings.ToUpper(root), filepath.Join(root, "Child")) {
		t.Fatalf("an upper-cased root was rejected")
	}
	if pathguard.Within(root, filepath.Join(root, "..", "Outside")) {
		t.Fatalf("an escape from %q was accepted", root)
	}
	dirs := pathguard.NormalizeDirs(
		[]string{filepath.Join(root, "One")},
		[]string{strings.ToUpper(filepath.Join(root, "One"))},
	)
	if len(dirs) != 1 {
		t.Fatalf("dirs = %v, want the two spellings deduped", dirs)
	}
}

func mustAbs(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
