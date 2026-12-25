package fspath_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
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

func TestResolveLenientWalksUpOnNonNotExistErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(file, "child")
	if _, err := fspath.ResolveExisting(nested); err == nil {
		t.Fatal("ResolveExisting resolved a path through a regular file")
	}
	resolvedFile, err := filepath.EvalSymlinks(file)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fspath.ResolveLenient(nested), filepath.Join(resolvedFile, "child"); got != want {
		t.Fatalf("lenient = %q, want %q", got, want)
	}
}

func TestALinkToAMissingPlaceLeadsThere(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(dir, "gone")
	symlink(t, gone, filepath.Join(root, "far"))
	symlink(t, filepath.Join("..", "gone"), filepath.Join(root, "near"))
	symlink(t, "loop", filepath.Join(root, "loop"))
	want := filepath.Join(fspath.ResolveLenient(dir), "gone", "cron.d", "x")
	for _, link := range []string{"far", "near"} {
		got := fspath.ResolveLenient(filepath.Join(root, link, "cron.d", "x"))
		if got != want {
			t.Errorf("through %s: %q, want %q", link, got, want)
		}
		if fspath.Within(fspath.ResolveLenient(root), got) {
			t.Errorf("a write through %s counts as inside the project", link)
		}
	}
	// A link to itself ends, wherever it is taken to lead.
	fspath.ResolveLenient(filepath.Join(root, "loop", "x"))
}

func TestWithinRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	outside := filepath.Join(dir, "outside")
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
	resolved, err := fspath.ResolveExisting(filepath.Join(link, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if fspath.Within(root, resolved) {
		t.Fatalf("resolved %q is within %q", resolved, root)
	}
	resolvedLink, err := fspath.ResolveExisting(link)
	if err != nil {
		t.Fatal(err)
	}
	if fspath.Within(root, resolvedLink) {
		t.Fatalf("resolved %q is within %q", resolvedLink, root)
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
			got := fspath.NormalizeDirs(tt.groups...)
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
	if !fspath.Within(root, filepath.Join(root, "Child")) {
		t.Fatalf("a child of %q was rejected", root)
	}
	if !fspath.Within(strings.ToUpper(root), filepath.Join(root, "Child")) {
		t.Fatalf("an upper-cased root was rejected")
	}
	if fspath.Within(root, filepath.Join(root, "..", "Outside")) {
		t.Fatalf("an escape from %q was accepted", root)
	}
	dirs := fspath.NormalizeDirs(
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

func TestWithinOnAbsolutePaths(t *testing.T) {
	for _, tc := range []struct {
		root, path string
		want       bool
	}{
		{"/a", "/a", true},
		{"/a", "/a/b", true},
		{"/a", "/ab", false},
		{"/a/b", "/a", false},
		{"/", "/etc/passwd", true},
		{"/a/", "/a/b", true},
		{"/a", "/a/../b", false},
		{"/a/./b", "/a/b/c", true},
	} {
		if got := fspath.Within(tc.root, tc.path); got != tc.want {
			t.Errorf("Within(%q, %q) = %v, want %v", tc.root, tc.path, got, tc.want)
		}
	}
	if n := testing.AllocsPerRun(100, func() { fspath.Within("/home/me/repo", "/home/me/repo/main.go") }); n != 0 && runtime.GOOS != "windows" { // where such a path has no drive and is resolved
		t.Fatalf("Within allocates %v times", n)
	}
}

func TestReadableBelowSkipsSecretsAndPseudoFilesystems(t *testing.T) {
	cases := []struct {
		name, root, path string
		want             bool
	}{
		{"file under a dot directory root", "/home/me/.config/app", "/home/me/.config/app/notes.txt", true},
		{"secret part below the root", "/home/me/repo", "/home/me/repo/secrets/key.pem", false},
		{"pseudo filesystem below a walk from root", "/", "/proc/x", false},
		{"file under a mounted disk below run", "/run/media/u/disk", "/run/media/u/disk/docs/a.txt", true},
	}
	for _, tc := range cases {
		if got := fspath.ReadableBelow(tc.root, tc.path); got != tc.want {
			t.Errorf("%s: ReadableBelow(%q, %q) = %v, want %v", tc.name, tc.root, tc.path, got, tc.want)
		}
	}
}

func TestResolveUnderMatchesAFullResolve(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "b", "f.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "a", "out")); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"a/b/f.go", "a/b", "a/out/x", "a/out", "a/missing/z", "a/b/../b/f.go", "."} {
		path := filepath.Join(root, rel)
		for _, lenient := range []bool{true, false} {
			want, wantErr := fspath.ResolveExisting(path)
			if lenient {
				want, wantErr = fspath.ResolveLenient(path), nil
			}
			got, err := fspath.ResolveUnder(root, path, lenient)
			if got != want || (err == nil) != (wantErr == nil) {
				t.Errorf("ResolveUnder(%s, lenient %v) = %q, %v; want %q, %v", rel, lenient, got, err, want, wantErr)
			}
		}
	}
}
