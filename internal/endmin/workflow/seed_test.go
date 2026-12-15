package workflow

import (
	"bytes"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

func embeddedContracts(t *testing.T) map[string][]byte {
	t.Helper()
	root := contractsRoot + "/workers"
	out := make(map[string][]byte)
	err := fs.WalkDir(AssetFiles(), root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, readErr := fs.ReadFile(AssetFiles(), path)
		if readErr != nil {
			return readErr
		}
		out[strings.TrimPrefix(path, contractsRoot+"/")] = data
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded contracts: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no embedded worker contracts found")
	}
	return out
}

func TestOpenSeedsWorkerContracts(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open err = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close err = %v", err)
		}
	})

	for rel, want := range embeddedContracts(t) {
		got, err := store.FS.ReadFile(rel)
		if err != nil {
			t.Fatalf("ReadFile(%q) err = %v", rel, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("ReadFile(%q) = %q, want the embedded bytes", rel, got)
		}
	}
}

func TestOpenKeepsExistingAndRestoresMissingContracts(t *testing.T) {
	contracts := embeddedContracts(t)
	keys := make([]string, 0, len(contracts))
	for rel := range contracts {
		keys = append(keys, rel)
	}
	slices.Sort(keys)
	kept := keys[0]
	var restored string
	if len(keys) > 1 {
		restored = keys[1]
	}

	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatalf("Open err = %v", err)
	}
	if err := store.FS.WriteFile(kept, []byte("custom"), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) err = %v", kept, err)
	}
	if restored != "" {
		if err := store.FS.Remove(restored); err != nil {
			t.Fatalf("Remove(%q) err = %v", restored, err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close err = %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen err = %v", err)
	}
	t.Cleanup(func() {
		if err := reopened.Close(); err != nil {
			t.Errorf("Close err = %v", err)
		}
	})

	got, err := reopened.FS.ReadFile(kept)
	if err != nil {
		t.Fatalf("ReadFile(%q) err = %v", kept, err)
	}
	if string(got) != "custom" {
		t.Fatalf("ReadFile(%q) = %q, want the custom bytes to survive", kept, got)
	}
	if restored == "" {
		t.Skip("only one embedded contract; nothing to restore")
	}
	got, err = reopened.FS.ReadFile(restored)
	if err != nil {
		t.Fatalf("ReadFile(%q) err = %v", restored, err)
	}
	if !bytes.Equal(got, contracts[restored]) {
		t.Fatalf("ReadFile(%q) = %q, want the embedded bytes to be restored", restored, got)
	}
}
