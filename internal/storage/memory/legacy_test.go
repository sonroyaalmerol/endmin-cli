package memory

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func kvFrame(log []byte, op byte, bucket, key string, value []byte) []byte {
	payload := []byte{op}
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(bucket)))
	payload = append(payload, bucket...)
	payload = binary.BigEndian.AppendUint32(payload, uint32(len(key)))
	payload = append(append(payload, key...), value...)
	log = binary.BigEndian.AppendUint32(log, uint32(len(payload)+crc32.Size))
	log = binary.BigEndian.AppendUint32(log, crc32.Checksum(payload, crc32.MakeTable(crc32.Castagnoli)))
	return append(log, payload...)
}

type kvEntry struct {
	bucket, key string
	value       []byte
}

type legacyRecord interface {
	RepoMeta | Rule | Topic | []IndexEntry | []Observation
}

func encode[R legacyRecord](t *testing.T, value R) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeLegacy(t *testing.T, entries ...kvEntry) (dir, legacy string) {
	t.Helper()
	const put, commit = 1, 3
	var log []byte
	for _, entry := range entries {
		log = kvFrame(log, put, entry.bucket, entry.key, entry.value)
	}
	log = kvFrame(log, commit, "", "", nil)
	dir = t.TempDir()
	legacy = filepath.Join(dir, legacyDBName)
	if err := os.WriteFile(legacy, log, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, legacy
}

func openOver(t *testing.T, dir string, repo RepoIdentity) *Store {
	t.Helper()
	store, err := Open(t.Context(), dir, repo)
	if err != nil {
		t.Fatalf("open over a legacy file: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func keptValue(t *testing.T, store *Store, bucket, key string) string {
	t.Helper()
	var value []byte
	err := store.view(func(tx *sql.Tx) (err error) {
		value, _, err = store.getMeta(tx, legacyKeptPrefix+bucket+scopeSep+key)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(value)
}

func TestImportedTopicsAreArtifacts(t *testing.T) {
	dir, _ := writeLegacy(t, kvEntry{"memory", "user/topic/deploys", encode(t, Topic{Slug: "deploys", Content: "Argo CD"})})
	store := openOver(t, dir, RepoIdentity{})
	document, err := store.engine.Artifacts.Read(t.Context(), topicURI(userKey, "deploys"), 0)
	if err != nil || string(document.Content) != "Argo CD" {
		t.Errorf("artifact = %q, %v; want the imported topic indexed", document.Content, err)
	}
}

func TestAnUnreadableLegacyEntryIsKeptAside(t *testing.T) {
	dir, _ := writeLegacy(t, kvEntry{"memory", "user/topic/deploys", []byte("{torn")})
	store := openOver(t, dir, RepoIdentity{})
	if kept := keptValue(t, store, "memory", "user/topic/deploys"); kept != "{torn" {
		t.Errorf("kept %q, want the unreadable bytes under %s", kept, legacyKeptPrefix)
	}
}

func TestALegacyTopicOfAMalformedRepositoryKeyIsKeptAside(t *testing.T) {
	const key = "repo/bad id/topic/deploys"
	value := encode(t, Topic{Slug: "deploys", Content: "Argo CD"})
	dir, _ := writeLegacy(t, kvEntry{"memory", key, value})
	store := openOver(t, dir, RepoIdentity{})
	if kept := keptValue(t, store, "memory", key); kept != string(value) {
		t.Errorf("kept %q, want the topic no artifact URI can name under %s", kept, legacyKeptPrefix)
	}
}

func TestWritingAfterReopeningAdvancesTheImportedVersion(t *testing.T) {
	dir, _ := writeLegacy(t, kvEntry{"meta", "version", []byte("41")})
	first, err := Open(t.Context(), dir, RepoIdentity{})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	store := openOver(t, dir, RepoIdentity{})
	if err := store.SetInstructions(ScopeUser, "run gofmt"); err != nil {
		t.Fatal(err)
	}
	if version := store.Version(); version != 42 {
		t.Errorf("version = %d, want 42, one past the imported counter", version)
	}
}

func TestOpeningImportsTheLegacyMemoryFile(t *testing.T) {
	repo := RepoIdentity{ID: "legacyrepo000001"}
	dir, legacy := writeLegacy(t, []kvEntry{
		{"meta", "version", []byte("41")},
		{"meta", "trust/" + repo.ID, []byte("yes")},
		{"meta", "repo/" + repo.ID, encode(t, RepoMeta{ID: repo.ID, RunsSinceConsolidate: 2})},
		{"instructions", "user#role:technician", []byte("be careful")},
		{"instructions", "repo/" + repo.ID, []byte("run gofmt")},
		{"rules", "repo/" + repo.ID + "/tests", encode(t, Rule{Name: "tests", Globs: []string{"**/*_test.go"}, Content: "table tests"})},
		{"memory", "user/topic/deploys", encode(t, Topic{Slug: "deploys", Title: "Deploys", Content: "Argo CD"})},
		{"memory", "user/index", encode(t, []IndexEntry{{Slug: "deploys"}})},
		{"journal", "repo/" + repo.ID + "/pending", encode(t, []Observation{{Summary: "fixed it"}})},
	}...)

	store := openOver(t, dir, repo)
	snap, snapErr := store.Snapshot()
	role, roleErr := store.InstructionsFor(ScopeUser, "role:technician")
	own, ownErr := store.Instructions(ScopeRepo)
	trusted, _, trustErr := store.RepoTrust()
	meta, _, metaErr := store.ReadMeta()
	journal, journalErr := store.Observations()
	topic, _, topicErr := store.Topic(ScopeUser, "deploys")
	if err := errors.Join(snapErr, roleErr, ownErr, trustErr, metaErr, journalErr, topicErr); err != nil {
		t.Fatal(err)
	}

	if role != "be careful" || own != "run gofmt" || !trusted || meta.RunsSinceConsolidate != 2 || snap.Version != 41 {
		t.Errorf("imported role %q, repo %q, trust %v, runs %d, version %d; want every legacy value", role, own, trusted, meta.RunsSinceConsolidate, snap.Version)
	}
	if len(snap.RepoRules) != 1 || snap.RepoRules[0].Globs[0] != "**/*_test.go" {
		t.Errorf("rules = %+v, want the legacy rule with its glob", snap.RepoRules)
	}
	if len(snap.UserIndex) != 1 || topic.Content != "Argo CD" || len(journal) != 1 {
		t.Errorf("index %+v, topic %q, journal %+v; want the legacy topic and observation", snap.UserIndex, topic.Content, journal)
	}
	if _, err := os.Stat(legacy); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the legacy file is still there: %v", err)
	}
}
