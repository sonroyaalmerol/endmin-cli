package llm

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditFileDiffLineCountChanges(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		old      string
		new      string
		all      bool
		updated  string
		wantBody string
		count    int
	}{
		{
			name:     "whole line deletion",
			content:  "a\nfoo\nb\n",
			old:      "foo\n",
			new:      "",
			updated:  "a\nb\n",
			wantBody: "@@ -1,3 +1,2 @@\n a\n-foo\n b",
			count:    1,
		},
		{
			name:     "two line deletion",
			content:  "keep\nx1\nx2\ntail\n",
			old:      "x1\nx2\n",
			new:      "",
			updated:  "keep\ntail\n",
			wantBody: "@@ -1,4 +1,2 @@\n keep\n-x1\n-x2\n tail",
			count:    1,
		},
		{
			name:     "whole file deletion",
			content:  "only\n",
			old:      "only\n",
			new:      "",
			updated:  "",
			wantBody: "@@ -1,1 +0,0 @@\n-only",
			count:    1,
		},
		{
			name:     "line insertion",
			content:  "a\nb\nc\n",
			old:      "b\n",
			new:      "b\nx\n",
			updated:  "a\nb\nx\nc\n",
			wantBody: "@@ -1,3 +1,4 @@\n a\n-b\n+b\n+x\n c",
			count:    1,
		},
		{
			name:     "multiline to single line",
			content:  "a\nx\ny\nb\n",
			old:      "x\ny\n",
			new:      "z\n",
			updated:  "a\nz\nb\n",
			wantBody: "@@ -1,4 +1,3 @@\n a\n-x\n-y\n+z\n b",
			count:    1,
		},
		{
			name:     "replaceall with multiline old",
			content:  "a\nx\ny\nb\nc\nd\ne\nf\ng\nh\ni\nx\ny\nz\n",
			old:      "x\ny\n",
			new:      "Q\n",
			all:      true,
			updated:  "a\nQ\nb\nc\nd\ne\nf\ng\nh\ni\nQ\nz\n",
			wantBody: "@@ -1,6 +1,5 @@\n a\n-x\n-y\n+Q\n b\n c\n d\n@@ -9,6 +8,5 @@\n g\n h\n i\n-x\n-y\n+Q\n z",
			count:    2,
		},
		{
			name:     "replaceall on one line",
			content:  "x x y\n",
			old:      "x",
			new:      "z",
			all:      true,
			updated:  "z z y\n",
			wantBody: "@@ -1,1 +1,1 @@\n-x x y\n+z z y",
			count:    2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			w := workspace{root: root}
			if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			args := fmt.Sprintf(`{"path":"a.txt","old":%q,"new":%q,"replaceAll":%v}`, tc.old, tc.new, tc.all)
			out, err := runTool(t, w, EditFileToolName, args)
			if err != nil {
				t.Fatalf("%v", err)
			}
			want := "--- a.txt\n+++ a.txt\n" + tc.wantBody + fmt.Sprintf("\nreplaced %d occurrence(s)", tc.count)
			if out != want {
				t.Fatalf("diff =\n%s\nwant\n%s", out, want)
			}
			data, err := os.ReadFile(filepath.Join(root, "a.txt"))
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != tc.updated {
				t.Fatalf("content = %q, want %q", data, tc.updated)
			}
		})
	}
}

// TestEditFilePreservesCRLF checks that a CRLF file can be edited with LF
// needles and that the line endings survive the write. Without the normalisation
// every edit would silently rewrite the whole file with LF, which shows up as a
// whole-file diff in a Windows contributor's commit.
func TestEditFilePreservesCRLF(t *testing.T) {
	root := t.TempDir()
	w := workspace{root: root}
	path := filepath.Join(root, "crlf.txt")
	if err := os.WriteFile(path, []byte("one\r\ntwo\r\nthree\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := `{"path":"crlf.txt","old":"two\n","new":"TWO\n"}`
	out, err := runTool(t, w, EditFileToolName, args)
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if !strings.Contains(out, "replaced 1 occurrence(s)") {
		t.Fatalf("out = %q", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatalf("diff carries CR: %q", out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "one\r\nTWO\r\nthree\r\n" {
		t.Fatalf("content = %q, want CRLF preserved", data)
	}
}

func TestApplyEditsIsLinear(t *testing.T) {
	var builder strings.Builder
	for range 20000 {
		builder.WriteString("x\n")
	}
	content := builder.String()
	offsets := matchOffsets(content, "x")
	if len(offsets) != 20000 {
		t.Fatalf("offsets = %d", len(offsets))
	}
	updated, changes := applyEdits(content, "x", "y", offsets)
	if len(changes) != 20000 {
		t.Fatalf("changes = %d", len(changes))
	}
	if strings.Contains(updated, "x") || strings.Count(updated, "y\n") != 20000 {
		t.Fatalf("updated content is wrong")
	}
	for index, change := range changes {
		if change.oldStart != index || change.oldEnd != index || change.newStart != index || change.newEnd != index {
			t.Fatalf("change %d = %+v", index, change)
		}
	}
}
