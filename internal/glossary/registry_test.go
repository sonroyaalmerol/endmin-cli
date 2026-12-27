package glossary_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
)

func hashOf(t *testing.T, file string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, glossary.File), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := glossary.Hash(root)
	if err != nil {
		t.Fatalf("hash %q: %v", file, err)
	}
	return hash
}

func TestAProjectWithoutAGlossaryFileHasNoHash(t *testing.T) {
	hash, err := glossary.Hash(t.TempDir())
	if err != nil || hash != "" {
		t.Fatalf("Hash = %q, %v; want the empty string, as there is no glossary to bind to", hash, err)
	}
}

func TestTheHashFollowsTheTermsAndNotTheirLayout(t *testing.T) {
	ordered := hashOf(t, "[[term]]\nid = \"a\"\ncanonical = \"apple\"\n[[term]]\nid = \"b\"\ncanonical = \"banana\"\n")
	reordered := hashOf(t, "# note\n[[term]]\nid = \"b\"\ncanonical = \"banana\"\n\n[[term]]\nid = \"a\"\ncanonical = \"apple\"\n")
	renamed := hashOf(t, "[[term]]\nid = \"a\"\ncanonical = \"apricot\"\n[[term]]\nid = \"b\"\ncanonical = \"banana\"\n")
	if ordered == "" || ordered != reordered {
		t.Errorf("hashes %q and %q differ; want one hash for the same terms", ordered, reordered)
	}
	if ordered == renamed {
		t.Errorf("hash %q stayed after a rename; want another one", ordered)
	}
}

func TestAGlossaryThatCannotBeReadHasNoHashButAnError(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, glossary.File), []byte("[[term"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hash, err := glossary.Hash(root); err == nil || hash != "" {
		t.Fatalf("Hash = %q, %v; want no hash and the parse error", hash, err)
	}
}

func TestTheHashIsTheLowercaseHexSHA256OfTheGlossaryAsWritten(t *testing.T) {
	root := t.TempDir()
	file := "# note\n[[term]]\nid = \"a\"\ncanonical = \"apple\"\n"
	if err := os.WriteFile(filepath.Join(root, glossary.File), []byte(file), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := glossary.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	written, err := loaded.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	hash, err := glossary.Hash(root)
	if want := fmt.Sprintf("%x", sha256.Sum256(written)); err != nil || hash != want {
		t.Fatalf("Hash = %q, %v; want %q", hash, err, want)
	}
}
