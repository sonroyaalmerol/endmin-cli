package codegraph

import (
	"slices"
	"testing"
)

// TestIndexRegexFileStripsCRLF pins Windows line-ending handling in the regex
// indexer: every declaration pattern is anchored at `^`, and a trailing `\r`
// would not stop the match but would leak into the recorded line text, so the
// parsed declaration must be identical to the LF version of the same file.
func TestIndexRegexFileStripsCRLF(t *testing.T) {
	lf := "message Foo {\n  string name = 1;\n}\n"
	crlf := "message Foo {\r\n  string name = 1;\r\n}\r\n"
	want := indexRegexFile("a.proto", []byte(lf))
	if len(want) != 1 {
		t.Fatalf("decls = %+v, want one", want)
	}
	got := indexRegexFile("a.proto", []byte(crlf))
	if !slices.Equal(got, want) {
		t.Fatalf("CRLF decls = %+v, want %+v", got, want)
	}
	if len(got) != 0 && got[0].Line != want[0].Line {
		t.Fatalf("line = %d, want %d", got[0].Line, want[0].Line)
	}
}
