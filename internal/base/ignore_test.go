package base_test

import (
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type check struct {
	path  string
	isDir bool
	want  bool
}

type fixture struct {
	name   string
	files  map[string]string
	checks []check
}

func TestMatcherConformance(t *testing.T) {
	fixtures := []fixture{
		{
			name:  "directory only",
			files: map[string]string{".gitignore": "foo/\n"},
			checks: []check{
				{"foo", true, true},
				{"foo", false, false},
				{"foo/bar", false, true},
				{"foo.txt", false, false},
			},
		},
		{
			name:  "root anchored",
			files: map[string]string{".gitignore": "/foo\n"},
			checks: []check{
				{"foo", false, true},
				{"a/foo", false, false},
			},
		},
		{
			name:  "middle slash anchored",
			files: map[string]string{".gitignore": "doc/frotz\n"},
			checks: []check{
				{"doc/frotz", false, true},
				{"a/doc/frotz", false, false},
			},
		},
		{
			name:  "basename at any depth",
			files: map[string]string{".gitignore": "frotz/\n"},
			checks: []check{
				{"frotz", true, true},
				{"a/frotz", true, true},
				{"a/frotz/x", false, true},
			},
		},
		{
			name:  "leading double star",
			files: map[string]string{".gitignore": "**/foo\n"},
			checks: []check{
				{"foo", false, true},
				{"a/foo", false, true},
				{"foo/x", false, true},
			},
		},
		{
			name:  "trailing double star",
			files: map[string]string{".gitignore": "abc/**\n"},
			checks: []check{
				{"abc", true, false},
				{"abc/x", false, true},
				{"x/abc", false, false},
			},
		},
		{
			name:  "trailing double star re-includes contents",
			files: map[string]string{".gitignore": "abc/**\n!abc/keep\n"},
			checks: []check{
				{"abc", true, false},
				{"abc/keep", false, false},
				{"abc/other", false, true},
			},
		},
		{
			name:  "middle double star",
			files: map[string]string{".gitignore": "a/**/b\n"},
			checks: []check{
				{"a/b", false, true},
				{"a/x/b", false, true},
				{"a/x/y/b", false, true},
				{"b", false, false},
			},
		},
		{
			name:  "negation last match wins",
			files: map[string]string{".gitignore": "*.log\n!important.log\n"},
			checks: []check{
				{"a.log", false, true},
				{"important.log", false, false},
				{"a/important.log", false, false},
			},
		},
		{
			name:  "parent exclusion cannot be undone",
			files: map[string]string{".gitignore": "dir/\n!dir/a\n"},
			checks: []check{
				{"dir", true, true},
				{"dir/a", false, true},
			},
		},
		{
			name:  "directory re-inclusion",
			files: map[string]string{".gitignore": "dir/\n!dir/\n"},
			checks: []check{
				{"dir", true, false},
				{"dir/a", false, false},
			},
		},
		{
			name:  "file re-inclusion",
			files: map[string]string{".gitignore": "dir/*\n!dir/keep\n"},
			checks: []check{
				{"dir/a", false, true},
				{"dir/keep", false, false},
			},
		},
		{
			name:  "escaped comment and negation",
			files: map[string]string{".gitignore": "\\#file\n\\!file\n"},
			checks: []check{
				{"#file", false, true},
				{"!file", false, true},
			},
		},
		{
			name:  "trailing spaces",
			files: map[string]string{".gitignore": "space   \nesc\\ \n"},
			checks: []check{
				{"space", false, true},
				{"esc ", false, true},
			},
		},
		{
			name: "nested overrides",
			files: map[string]string{
				".gitignore":     "*.txt\n",
				"sub/.gitignore": "!keep.txt\n",
			},
			checks: []check{
				{"keep.txt", false, true},
				{"sub/keep.txt", false, false},
				{"sub/other.txt", false, true},
			},
		},
		{
			name: "info exclude is lowest priority",
			files: map[string]string{
				".git/info/exclude": "excluded.txt\n",
				".gitignore":        "!excluded.txt\n",
			},
			checks: []check{
				{"excluded.txt", false, false},
				{"other.txt", false, false},
			},
		},
		{
			name:  "info exclude applies",
			files: map[string]string{".git/info/exclude": "excluded.txt\n"},
			checks: []check{
				{"excluded.txt", false, true},
			},
		},
		{
			name:  "character class negation",
			files: map[string]string{".gitignore": "[!a]*.txt\n"},
			checks: []check{
				{"b.txt", false, true},
				{"a.txt", false, false},
			},
		},
		{
			name:  "malformed pattern",
			files: map[string]string{".gitignore": "[\n"},
			checks: []check{
				{"x", false, false},
			},
		},
		{
			name:  "git directory is always ignored",
			files: map[string]string{},
			checks: []check{
				{".git", true, true},
				{".git/config", false, true},
				{"sub/.git/config", false, true},
			},
		},
	}
	for _, item := range fixtures {
		t.Run(item.name, func(t *testing.T) {
			root := t.TempDir()
			paths := make([]string, 0, len(item.files))
			for path := range item.files {
				paths = append(paths, path)
			}
			sort.Strings(paths)
			for _, path := range paths {
				full := filepath.Join(root, filepath.FromSlash(path))
				if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(full, []byte(item.files[path]), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			matcher := base.NewIgnoreMatcher(root)
			for _, want := range item.checks {
				if got := matcher.Ignored(want.path, want.isDir); got != want.want {
					t.Errorf("Ignored(%q, %v) = %v, want %v", want.path, want.isDir, got, want.want)
				}
			}
		})
	}
}

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern string
		rel     string
		want    bool
	}{
		{"*.go", "a/b.go", true},
		{"*.go", "a/b.txt", false},
		{"**/foo", "a/b/foo", true},
		{"a/**/b", "a/x/y/b", true},
		{"abc/**", "abc/x/y", true},
		{"abc/**", "abc", false},
		{"abc/**", "abc/x", true},
		{"**/abc/**", "abc", false},
		{"**/abc/**", "abc/x", true},
		{"[!a].txt", "b.txt", true},
		{"[!a].txt", "a.txt", false},
		{"[", "x", false},
	}
	for _, item := range cases {
		if got := base.MatchIgnore(item.pattern, item.rel); got != item.want {
			t.Errorf("Match(%q, %q) = %v, want %v", item.pattern, item.rel, got, item.want)
		}
	}
}

func TestMatcherReadsGitignoreLazily(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", ".gitignore"), []byte("*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	matcher := base.NewIgnoreMatcher(root)
	if matcher.Ignored("a/x.tmp", false) != true {
		t.Fatal("expected the nested rule to apply")
	}
	if err := os.WriteFile(filepath.Join(root, "a", ".gitignore"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if !matcher.Ignored("a/x.tmp", false) {
		t.Fatal("expected the cached rule set to persist")
	}
	if strings.Contains(filepath.ToSlash(root), "\\") {
		t.Fatal("unexpected separator")
	}
}

func TestMatcherCachesRepeatedLookups(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		".gitignore":     "*.log\n",
		"a/.gitignore":   "!keep.log\nbuild/\n",
		"a/b/c/deep.txt": "",
		"a/b/c/deep.log": "",
		"a/b/c/keep.log": "",
	}
	for path, content := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	matcher := base.NewIgnoreMatcher(root)
	checks := []check{
		{"a", true, false},
		{"a/keep.log", false, false},
		{"a/other.log", false, true},
		{"a/build", true, true},
		{"a/build/x", false, true},
		{"a/b/c", true, false},
		{"a/b/c/deep.txt", false, false},
		{"a/b/c/deep.log", false, true},
		{"a/b/c/keep.log", false, false},
	}
	for round := range 3 {
		for _, want := range checks {
			if got := matcher.Ignored(want.path, want.isDir); got != want.want {
				t.Fatalf("round %d Ignored(%q, %v) = %v, want %v", round, want.path, want.isDir, got, want.want)
			}
		}
	}
}
