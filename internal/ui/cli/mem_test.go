package cli

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/tier1"
	"github.com/sonroyaalmerol/endmin-cli/internal/testkit"
)

const planURI = "artifact://repo/run1/plan/plan.md"

type memCLI struct {
	agentDir string
	repo     string
}

func newMemCLI(t *testing.T) memCLI {
	t.Helper()
	return memCLI{agentDir: t.TempDir(), repo: testkit.GitRepo(t)}
}

func (c memCLI) args(sub string, rest ...string) []string {
	return append([]string{sub, "--agent-dir", c.agentDir, "--cwd", c.repo}, rest...)
}

func (c memCLI) kv(op string, rest ...string) []string {
	return append([]string{"kv", op, "--agent-dir", c.agentDir, "--cwd", c.repo}, rest...)
}

func (c memCLI) run(t *testing.T, stdin string, args []string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Mem(t.Context(), args, strings.NewReader(stdin), &out)
	return out.String(), err
}

func (c memCLI) must(t *testing.T, stdin string, args []string) string {
	t.Helper()
	out, err := c.run(t, stdin, args)
	if err != nil {
		t.Fatalf("mem %v must succeed: %v", args, err)
	}
	return out
}

func wantText(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Fatalf("output must contain %q:\n%s", want, out)
		}
	}
}

func TestMemShowKeepsTheScopesApart(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "prefer small reviewable diffs\n", c.args("set-instructions", "--scope", "user", "-"))
	c.must(t, "table tests only\n", c.args("set-rule", "--scope", "user", "--name", "tests", "--glob", "**/*_test.go", "-"))
	wantText(t, c.must(t, "", c.args("show", "--scope", "user")),
		"scope: user", "prefer small reviewable diffs", "rules: 1", "tests (**/*_test.go): table tests only")
	repo := c.must(t, "", c.args("show"))
	if strings.Contains(repo, "prefer small reviewable diffs") || !strings.Contains(repo, "rules: 0") {
		t.Fatalf("repo scope must not hold user memory:\n%s", repo)
	}
	c.must(t, "", c.args("set-rule", "--scope", "user", "--name", "tests", "--delete"))
	wantText(t, c.must(t, "", c.args("show", "--scope", "user")), "rules: 0")
}

func TestMemWritesOnlyUnderTheAgentDirectory(t *testing.T) {
	c := newMemCLI(t)
	before := treeSnapshot(t, c.repo)
	c.must(t, "curated\n", c.args("set-instructions", "--scope", "repo", "-"))
	c.must(t, "", c.args("consolidate"))
	if after := treeSnapshot(t, c.repo); !equalSnapshots(before, after) {
		t.Fatalf("mem must not change the repository: before %v after %v", before, after)
	}
	entries, err := os.ReadDir(c.agentDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "storage" {
		t.Fatalf("agent directory holds %v, want only the storage directory", entries)
	}
	info, err := os.Stat(storage.StatePath(c.agentDir))
	if err != nil {
		t.Fatalf("stat the store: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("store mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestMemClearRemovesOnlyTheNamedScope(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "user rules\n", c.args("set-instructions", "--scope", "user", "-"))
	c.must(t, "repo rules\n", c.args("set-instructions", "-"))
	c.must(t, "", c.args("clear", "--scope", "repo"))
	wantText(t, c.must(t, "", c.args("show", "--scope", "user")), "user rules")
	if repo := c.must(t, "", c.args("show")); strings.Contains(repo, "repo rules") {
		t.Fatalf("clear must empty the repo scope:\n%s", repo)
	}
}

func TestMemConsolidateLeavesTheRunsForAModel(t *testing.T) {
	c := newMemCLI(t)
	identity, err := memory.ResolveRepoID(t.Context(), c.repo)
	if err != nil {
		t.Fatal(err)
	}
	store, err := memory.Open(t.Context(), c.agentDir, identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.AppendObservation(memory.Observation{RunID: "run-1", Stage: "execute", Summary: "bounded the retry loop"}, true); err != nil {
		t.Fatalf("append observation: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	wantText(t, c.must(t, "", c.args("consolidate")), "0 topics, 1 finished runs waiting")
	reopened, err := memory.Open(t.Context(), c.agentDir, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := reopened.Close(); err != nil {
			t.Error(err)
		}
	}()
	if entries, err := reopened.Observations(); err != nil || len(entries) != 1 {
		t.Fatalf("consolidate must leave the journal for a model: %+v (%v)", entries, err)
	}
}

func TestMemReadPrintsTheAskedRevisionWithFlagsAfterTheURI(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "# Plan\nfirst\n", c.args("commit", planURI))
	c.must(t, "# Plan\nsecond\n", c.args("commit", planURI, "--expected-rev", "1"))
	latest := c.must(t, "", c.args("read", planURI))
	wantText(t, latest, "rev 2", "second")
	first := c.must(t, "", c.args("read", planURI, "--rev", "1", "--offset", "2", "--limit", "1"))
	wantText(t, first, "rev 1", "first")
	if strings.Contains(first, "# Plan") {
		t.Fatalf("offset 2 must skip the heading line:\n%s", first)
	}
}

func TestMemReadWithAHeadingPrintsOnlyThatSection(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "# Plan\n## Kept\nwanted\n## Other\nunwanted\n", c.args("commit", planURI))
	out := c.must(t, "", c.args("read", planURI, "--heading", "Kept"))
	wantText(t, out, "wanted")
	if strings.Contains(out, "unwanted") {
		t.Fatalf("a heading must limit the output to its section:\n%s", out)
	}
}

func TestMemCommitTakesTheContentFromAFile(t *testing.T) {
	c := newMemCLI(t)
	file := filepath.Join(t.TempDir(), "plan.md")
	if err := os.WriteFile(file, []byte("from a file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.must(t, "from stdin\n", c.args("commit", planURI, file))
	wantText(t, c.must(t, "", c.args("read", planURI)), "from a file")
}

func TestMemCommitAgainstAnOldRevisionFails(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "one\n", c.args("commit", planURI))
	if out, err := c.run(t, "two\n", c.args("commit", planURI)); err == nil {
		t.Fatalf("a commit that expects revision 0 of an existing artifact must fail, printed %q", out)
	}
}

func TestMemDiffComparesRevisionsAndArtifacts(t *testing.T) {
	c := newMemCLI(t)
	other := "artifact://repo/run1/plan/other.md"
	c.must(t, "old line\n", c.args("commit", planURI))
	c.must(t, "new line\n", c.args("commit", planURI, "--expected-rev", "1"))
	c.must(t, "other line\n", c.args("commit", other))
	wantText(t, c.must(t, "", c.args("diff", planURI)), "-old line", "+new line")
	wantText(t, c.must(t, "", c.args("diff", planURI, "--from", "2", "--to", "1")), "-new line", "+old line")
	wantText(t, c.must(t, "", c.args("diff", planURI, "--other", other)), "+other line")
}

func TestMemKVKeepsStateUntilItIsDeleted(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "", c.kv("set", "branch", "main"))
	wantText(t, c.must(t, "", c.kv("get", "branch")), "main")
	wantText(t, c.must(t, "", c.kv("list")), "branch")
	if out, err := c.run(t, "", c.kv("get", "--scope", "user", "branch")); err == nil {
		t.Fatalf("repo state must not be readable in the user scope, got %q", out)
	}
	c.must(t, "", c.kv("delete", "branch"))
	if out, err := c.run(t, "", c.kv("get", "branch")); err == nil {
		t.Fatalf("a deleted key must not be found, got %q", out)
	}
}

func TestMemKVTakesEverythingAfterADoubleDashAsArguments(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "", c.kv("set", "--", "flags", "--verbose"))
	wantText(t, c.must(t, "", c.kv("get", "flags")), "--verbose")
}

func TestMemKVWritesTheBucketItIsGiven(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "", c.kv("set", "--bucket", "rule", "style", `{"category":"code","content":"early returns"}`))
	wantText(t, c.must(t, "", c.args("show")), "rules: 1", "early returns")
}

func TestMemRecallFindsCommittedArtifactsAndUserRules(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "# Retries\nbackoff with jitter\n", c.args("commit", planURI))
	c.must(t, "jitter every timer\n", c.args("set-rule", "--scope", "user", "--name", "timers", "-"))
	wantText(t, c.must(t, "", c.args("recall", "jitter")), planURI, "timers")
	if out := c.must(t, "", c.args("recall", "jitter", "--limit", "1")); strings.Count(out, "\n") != 1 {
		t.Fatalf("--limit 1 must print one match:\n%s", out)
	}
	if out := c.must(t, "", c.args("recall", "jitter", "--scope", "repo")); strings.Contains(out, "timers") {
		t.Fatalf("--scope repo must leave user rules out:\n%s", out)
	}
}

func (c memCLI) configure(t *testing.T, values map[string]string) {
	t.Helper()
	err := WithStore(c.agentDir, func(store *settings.Store) error {
		for key, value := range values {
			if err := store.Set(key, value); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (c memCLI) configureEmbedder(t *testing.T) {
	t.Helper()
	c.configure(t, map[string]string{"memory.embed.base_url": testkit.EmbeddingServer(t).URL, "memory.embed.model": "small"})
}

func TestMemCommitAndRecallUseTheConfiguredEmbedder(t *testing.T) {
	c := newMemCLI(t)
	c.configureEmbedder(t)
	c.must(t, "backoff with jitter\n", c.args("commit", planURI))
	wantText(t, c.must(t, "", c.args("recall", "zebra")), planURI)
}

func captureDefaultLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logged bytes.Buffer
	logger, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() {
		slog.SetDefault(logger)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	return &logged
}

func TestMemRecallWarnsThatTheEmbedderSettingsAreIncomplete(t *testing.T) {
	c := newMemCLI(t)
	c.configure(t, map[string]string{"memory.embed.model": "small"})
	c.must(t, "backoff with jitter\n", c.args("commit", planURI))
	logged := captureDefaultLog(t)
	c.must(t, "", c.args("recall", "jitter"))
	wantText(t, logged.String(), "level=WARN", "recall matches words only", "memory.embed.base_url")
}

func TestMemRecallMatchesOnlyWordsWhenTheEmbedderSettingsAreIncomplete(t *testing.T) {
	c := newMemCLI(t)
	c.configure(t, map[string]string{"memory.embed.model": "small"})
	c.must(t, "backoff with jitter\n", c.args("commit", planURI))
	wantText(t, c.must(t, "", c.args("recall", "jitter")), planURI)
	if out := c.must(t, "", c.args("recall", "zebra")); strings.Contains(out, planURI) {
		t.Fatalf("recall of an absent word must not find the artifact without an embedder:\n%s", out)
	}
}

func TestMemLeavesAnUnconfiguredAgentDirectoryWithoutSettings(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "backoff with jitter\n", c.args("commit", planURI))
	if _, err := os.Stat(filepath.Join(c.agentDir, settings.DBName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the settings database = %v, want none created by a memory command", err)
	}
}

func TestMemCompactIndexesArtifactsCommittedBeforeTheEmbedder(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "backoff with jitter\n", c.args("commit", planURI))
	c.configureEmbedder(t)
	wantText(t, c.must(t, "", c.args("compact")), "nothing to compact", "artifacts indexed for vector search: 1")
	wantText(t, c.must(t, "", c.args("recall", "zebra")), planURI)
}

func TestMemSetInstructionsKeepsThemForTheNamedAudience(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "", c.args("set-instructions", "ask first", "--for", "workflow:ops"))
	wantText(t, c.must(t, "", c.args("show")), "- for workflow:ops:", "ask first")
}

func TestMemCompactReportsThatNothingIsEligible(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "body\n", c.args("commit", planURI))
	wantText(t, c.must(t, "", c.args("compact", "--age", "0s")), "nothing to compact")
}

func commitAcrossTwoSegments(t *testing.T, agentDir string) {
	t.Helper()
	engine, err := storage.OpenEngine(t.Context(), agentDir)
	if err != nil {
		t.Fatal(err)
	}
	log, err := segment.Open(filepath.Dir(storage.StatePath(agentDir)), segment.Options{SegmentBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	store := artifact.New(engine.DB, log, engine.Cold)
	for _, name := range []string{"plan", "later"} {
		uri := artifact.URI{Scope: "repo", RunID: "run1", Stage: "plan", Name: name}
		if _, err := store.Commit(t.Context(), artifact.Change{URI: uri, Content: []byte("archived " + name)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(log.Close(), engine.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestMemCompactExportsOnlySegmentsOlderThanTheAge(t *testing.T) {
	c := newMemCLI(t)
	commitAcrossTwoSegments(t, c.agentDir)
	wantText(t, c.must(t, "", c.args("compact", "--age", "1h")), "nothing to compact")
	wantText(t, c.must(t, "", c.args("compact", "--age", "0s")), "exported:\nartifact-", ".parquet")
	wantText(t, c.must(t, "", c.args("read", planURI)), "archived plan")
}

func TestMemVerifyReportsGlossaryStaleness(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "body\n", c.args("commit", planURI))
	wantText(t, c.must(t, "", c.args("verify")), "database: ok", "segments: ok", "artifacts: 1", planURI+" rev 1, glossary current")
	term := "[[term]]\nid = \"a\"\ncanonical = \"gadget\"\n"
	if err := os.WriteFile(filepath.Join(c.repo, glossary.File), []byte(term), 0o600); err != nil {
		t.Fatal(err)
	}
	wantText(t, c.must(t, "", c.args("verify")), planURI+" rev 1, glossary stale")
}

func flipMiddleByte(t *testing.T, segmentsDir string) {
	t.Helper()
	segments, err := filepath.Glob(filepath.Join(segmentsDir, "*"))
	if err != nil || len(segments) == 0 {
		t.Fatalf("a segment must have been written under %s: %v (%v)", segmentsDir, segments, err)
	}
	data, err := os.ReadFile(segments[0])
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(segments[0], data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMemVerifyFailsOnADamagedSegment(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "body\n", c.args("commit", planURI))
	flipMiddleByte(t, filepath.Join(filepath.Dir(storage.StatePath(c.agentDir)), "segments"))
	if out, err := c.run(t, "", c.args("verify")); err == nil {
		t.Fatalf("verify must fail on a changed segment, printed %q", out)
	}
}

func TestMemVerifyFailsOnADamagedStreamSegment(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "body\n", c.args("commit", planURI))
	log, err := storage.OpenStreamLog(c.agentDir)
	if err != nil {
		t.Fatal(err)
	}
	_, _, appendErr := log.Append(1, 0, []byte("a stream record"))
	if err := errors.Join(appendErr, log.Close()); err != nil {
		t.Fatal(err)
	}
	c.must(t, "", c.args("verify"))
	flipMiddleByte(t, filepath.Join(filepath.Dir(storage.StatePath(c.agentDir)), "streams", "segments"))
	if out, err := c.run(t, "", c.args("verify")); !errors.Is(err, segment.ErrCorrupt) {
		t.Fatalf("verify must fail on a changed stream segment: %v, printed %q", err, out)
	}
}

func TestMemVerifyFailsWhenTheDatabaseFailsItsIntegrityCheck(t *testing.T) {
	c := newMemCLI(t)
	c.must(t, "body\n", c.args("commit", planURI))
	engine, err := storage.OpenEngine(t.Context(), c.agentDir)
	if err != nil {
		t.Fatal(err)
	}
	err = engine.DB.Update(t.Context(), func(tx *sql.Tx) error {
		for _, statement := range []string{
			`CREATE TABLE probe (a, b)`,
			`CREATE INDEX probe_index ON probe (a)`,
			`INSERT INTO probe VALUES (1, 2)`,
			`PRAGMA writable_schema = ON`,
			`UPDATE sqlite_schema SET sql = 'CREATE INDEX probe_index ON probe (b)' WHERE name = 'probe_index'`,
		} {
			if _, err := tx.ExecContext(t.Context(), statement); err != nil {
				return err
			}
		}
		return nil
	})
	if err := errors.Join(err, engine.Close()); err != nil {
		t.Fatal(err)
	}
	out, err := c.run(t, "", c.args("verify"))
	if !errors.Is(err, errDatabaseDamaged) {
		t.Fatalf("verify must reject a database whose index fails the integrity check: %v, printed %q", err, out)
	}
}

func legacyKV(bucket, key, value string) []byte {
	const put, commit = 1, 3
	var log []byte
	frame := func(op byte, bucket, key, value string) {
		payload := binary.BigEndian.AppendUint16([]byte{op}, uint16(len(bucket)))
		payload = append(payload, bucket...)
		payload = binary.BigEndian.AppendUint32(payload, uint32(len(key)))
		payload = append(append(payload, key...), value...)
		log = binary.BigEndian.AppendUint32(log, uint32(len(payload)+crc32.Size))
		log = binary.BigEndian.AppendUint32(log, crc32.Checksum(payload, crc32.MakeTable(crc32.Castagnoli)))
		log = append(log, payload...)
	}
	frame(put, bucket, key, value)
	frame(commit, "", "", "")
	return log
}

func TestMemMigrateImportsEveryLegacyStore(t *testing.T) {
	c := newMemCLI(t)
	journal := `{"type":"session","id":"s1","cwd":"/work","created":"2026-01-02T03:04:05Z"}` + "\n"
	metric := `{"ts":"2024-01-01T00:00:00Z","scope":{"runId":"run-1"}}` + "\n"
	legacy := map[string][]byte{
		"settings.db":       legacyKV("values", "theme", "dark"),
		"memory.db":         legacyKV("instructions", "user", "imported from the old memory"),
		"workflow-store.db": legacyKV("notes", "kept", "value"),
		filepath.Join("metrics", "2024-01-01.jsonl"): []byte(metric),
		filepath.Join("sessions", "s1.jsonl"):        []byte(journal),
		filepath.Join("runs", "run-1", "meta.cbor"):  {0xa0},
	}
	for name, data := range legacy {
		path := filepath.Join(c.agentDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	wantText(t, c.must(t, "", c.args("migrate")), "state v1 applied", "legacy:memory v1 applied",
		"legacy:workflow-store v1 applied", "legacy:metrics v1 applied", "legacy:sessions v1 applied", "legacy:runs v1 applied")
	wantText(t, c.must(t, "", c.args("show", "--scope", "user")), "imported from the old memory")

	db, err := tier1.OpenSettingsSQLite(t.Context(), filepath.Join(c.agentDir, "settings.db"), 0o600)
	if err != nil {
		t.Fatalf("settings.db must be a SQLite database after migrate: %v", err)
	}
	var theme []byte
	err = db.ViewTx(t.Context(), func(tx *tier1.Tx) (err error) {
		theme, _, err = tx.Get("values", "theme")
		return err
	})
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	if string(theme) != "dark" {
		t.Fatalf("theme = %q, want the legacy setting", theme)
	}
}

func TestMemRejectsBadArguments(t *testing.T) {
	c := newMemCLI(t)
	cases := map[string][]string{
		"no subcommand":                 {},
		"unknown subcommand":            {"bogus"},
		"show extra argument":           c.args("show", "extra"),
		"show unknown scope":            c.args("show", "--scope", "global"),
		"read without uri":              c.args("read"),
		"read bad uri":                  c.args("read", "plan.md"),
		"diff without uri":              c.args("diff"),
		"commit without uri":            c.args("commit"),
		"commit empty content":          c.args("commit", planURI),
		"commit missing file":           c.args("commit", planURI, filepath.Join(c.agentDir, "absent")),
		"kv without op":                 {"kv"},
		"kv unknown op":                 c.kv("drop", "key"),
		"kv get with a value":           c.kv("get", "key", "value"),
		"kv unknown scope":              c.kv("list", "--scope", "global"),
		"recall without query":          c.args("recall"),
		"set-instructions two texts":    c.args("set-instructions", "one", "two"),
		"set-instructions bad audience": c.args("set-instructions", "--for", "team:x", "text"),
		"set-rule without name":         c.args("set-rule", "content"),
		"set-rule delete with content":  c.args("set-rule", "--name", "x", "--delete", "content"),
		"set-rule empty content":        c.args("set-rule", "--name", "x"),
		"consolidate extra argument":    c.args("consolidate", "extra"),
		"clear without scope":           c.args("clear"),
		"compact negative age":          c.args("compact", "--age", "-1s"),
		"compact extra argument":        c.args("compact", "extra"),
		"verify without a store":        {"verify", "--agent-dir", t.TempDir()},
		"migrate extra argument":        c.args("migrate", "extra"),
	}
	for name, args := range cases {
		if err := Mem(t.Context(), args, strings.NewReader(""), io.Discard); err == nil {
			t.Errorf("%s: mem %v must fail", name, args)
		}
	}
}

func treeSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			out[path] = "dir"
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		out[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return out
}

func equalSnapshots(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}
