package settings_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelsdev"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

func open(t *testing.T, dir string) *settings.Store {
	t.Helper()
	store, err := settings.Open(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close %s: %v", dir, err)
		}
	})
	return store
}

func TestSetRoundTripsEveryKind(t *testing.T) {
	store := open(t, t.TempDir())
	cases := []struct {
		key  string
		raw  string
		want string
	}{
		{"agy.path", "  /opt/agy  ", "/opt/agy"},
		{"tui.mouse", " off ", "off"},
		{"backup.max_mb", "4", "4"},
		{"fs.advertise", "TRUE", "true"},
		{"permission.timeout", "1500ms", "1.5s"},
		{"add_dirs", " /a , /b\n/c, ,", `["/a","/b","/c"]`},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			if err := store.Set(tc.key, tc.raw); err != nil {
				t.Fatalf("Set(%q, %q) err = %v", tc.key, tc.raw, err)
			}
			entry, err := store.Get(tc.key)
			if err != nil {
				t.Fatalf("Get(%q) err = %v", tc.key, err)
			}
			if entry.Value != tc.want {
				t.Fatalf("Get(%q).Value = %q, want %q", tc.key, entry.Value, tc.want)
			}
			if entry.Source != settings.SourceDB {
				t.Fatalf("Get(%q).Source = %v, want db", tc.key, entry.Source)
			}
		})
	}
}

func TestTypedHelpers(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.Set("backup.max_mb", "7"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if err := store.Set("fs.advertise", "true"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if err := store.Set("cancel.grace", "2s"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if err := store.Set("skills.roots", "/a,/b"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if got, err := store.Int("backup.max_mb"); err != nil || got != 7 {
		t.Fatalf("Int = %d, %v", got, err)
	}
	if got, err := store.Bool("fs.advertise"); err != nil || !got {
		t.Fatalf("Bool = %v, %v", got, err)
	}
	if got, err := store.Duration("cancel.grace"); err != nil || got.Seconds() != 2 {
		t.Fatalf("Duration = %v, %v", got, err)
	}
	if got, err := store.List("skills.roots"); err != nil || len(got) != 2 || got[0] != "/a" {
		t.Fatalf("List = %v, %v", got, err)
	}
	if _, err := store.Int("agy.path"); err == nil {
		t.Fatal("Int on a string key must fail")
	}
}

func TestAgyLifecycleRejectsInvalidValues(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	for _, tc := range []struct{ key, raw string }{
		{"agy.auto_install", "maybe"},
		{"agy.auto_update", "sometimes"},
		{"agy.update_interval", "soon"},
		{"agy.update_interval", "-1h"},
		{"agy.retry_interval", "later"},
		{"agy.retry_interval", "-5m"},
	} {
		if err := store.Set(tc.key, tc.raw); err == nil {
			t.Fatalf("Set(%q, %q) must fail", tc.key, tc.raw)
		}
	}
	other := open(t, dir)
	for _, key := range []string{"agy.auto_install", "agy.auto_update", "agy.update_interval", "agy.retry_interval", "agy.install_base_url"} {
		entry, err := other.Get(key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", key, err)
		}
		if entry.Source != settings.SourceDefault {
			t.Fatalf("%s was written as %q", entry.Key, entry.Value)
		}
	}
}

func TestRejectsInvalidValuesWithoutWriting(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	cases := []struct{ key, raw string }{
		{"log.level", "trace"},
		{"tui.mouse", "sometimes"},
		{"permission.timeout", "soon"},
		{"permission.timeout", "-1s"},
		{"backup.max_mb", "many"},
		{"backup.max_mb", "-2"},
		{"fs.advertise", "maybe"},
	}
	for _, tc := range cases {
		if err := store.Set(tc.key, tc.raw); err == nil {
			t.Fatalf("Set(%q, %q) must fail", tc.key, tc.raw)
		}
	}
	other := open(t, dir)
	entries, err := other.Entries()
	if err != nil {
		t.Fatalf("Entries err = %v", err)
	}
	for _, entry := range entries {
		if entry.Source != settings.SourceDefault {
			t.Fatalf("%s was written as %q", entry.Key, entry.Value)
		}
	}
}

func TestUnknownKey(t *testing.T) {
	store := open(t, t.TempDir())
	if _, err := store.Get("nope"); err == nil {
		t.Fatal("Get on an unknown key must fail")
	}
	if err := store.Set("nope", "x"); err == nil {
		t.Fatal("Set on an unknown key must fail")
	}
	if err := store.Unset("nope"); err == nil {
		t.Fatal("Unset on an unknown key must fail")
	}
}

func TestOverlayPrecedence(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.Set("log.level", "warn"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	overlay, err := store.WithOverlay(map[string]string{"log.level": "debug", "backup.max_mb": "3"})
	if err != nil {
		t.Fatalf("WithOverlay err = %v", err)
	}
	entry, err := overlay.Get("log.level")
	if err != nil {
		t.Fatalf("Get err = %v", err)
	}
	if entry.Value != "debug" || entry.Source != settings.SourceFlag {
		t.Fatalf("overlay = %+v", entry)
	}
	entry, err = store.Get("log.level")
	if err != nil {
		t.Fatalf("Get err = %v", err)
	}
	if entry.Value != "warn" || entry.Source != settings.SourceDB {
		t.Fatalf("base = %+v", entry)
	}
	if _, err := store.WithOverlay(map[string]string{"log.level": "trace"}); err == nil {
		t.Fatal("WithOverlay must validate")
	}
	if _, err := store.WithOverlay(map[string]string{"nope": "x"}); err == nil {
		t.Fatal("WithOverlay must reject unknown keys")
	}
}

// seedRaw writes rows straight into a settings db, as an older release left it.
func seedRaw(t *testing.T, dir string, rows map[string]string, doc string) {
	t.Helper()
	db, err := basepkg.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *basepkg.Tx) error {
		for key, value := range rows {
			if err := tx.Put("values", key, []byte(value)); err != nil {
				return err
			}
		}
		if doc != "" {
			return tx.Put("docs", "modelconfig", []byte(doc))
		}
		return nil
	}); err != nil {
		t.Fatalf("seed rows: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
}

// rawValue reads a stored row without the settings layer.
func rawValue(t *testing.T, dir, key string) (string, bool) {
	t.Helper()
	db, err := basepkg.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	var value string
	found := false
	if err := db.View(func(tx *basepkg.Tx) error {
		raw, ok := tx.Get("values", key)
		value, found = string(raw), ok
		return nil
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return value, found
}

func TestOpenDropsRetiredKeys(t *testing.T) {
	dir := t.TempDir()
	seedRaw(t, dir, map[string]string{
		"driver":         "acp",
		"driver.command": "npx agent",
		"models.cycle":   `["zai/a"]`,
		"default.model":  "zai/glm-5.4",
	}, `{"driver":"api","stages":{"plan":["zai/old"]},"roles":{"primary":["zai/a"]}}`)
	store := open(t, dir)
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig after open = %v, want the retired keys gone so the strict parser accepts it", err)
	}
	if got := cfg.Chain(spec.Primary); len(got) != 1 || got[0] != "zai/a" {
		t.Fatalf("primary chain = %v, want the roles kept", got)
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(doc), "stages") || strings.Contains(string(doc), "driver") {
		t.Fatalf("model config still carries a retired key: %s", doc)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"driver", "driver.command", "models.cycle"} {
		if _, found := rawValue(t, dir, key); found {
			t.Fatalf("row %q survived the open", key)
		}
	}
	// default.model is not retired: MigrateLegacyDefaultModel moves it into
	// the primary role and needs the row to still be there.
	if value, found := rawValue(t, dir, "default.model"); !found || value != "zai/glm-5.4" {
		t.Fatalf("default.model = %q, %v; want the row kept for its migration", value, found)
	}
}

func TestOpenWithoutRetiredKeysDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	seedRaw(t, dir, map[string]string{"default.effort": "high"}, `{"roles":{"primary":["zai/a"]}}`)
	before, err := os.Stat(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatal(err)
	}
	if err := open(t, dir).Close(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() {
		t.Fatalf("db grew from %d to %d bytes on an open with nothing to retire", before.Size(), after.Size())
	}
}

func TestRetiredKeysAreUnknown(t *testing.T) {
	store := open(t, t.TempDir())
	for _, key := range []string{"driver", "driver.command", "models.cycle", "default.model"} {
		if _, err := store.Get(key); err == nil {
			t.Fatalf("Get(%q) succeeded, want an unknown key", key)
		}
		if err := store.Set(key, "x"); err == nil {
			t.Fatalf("Set(%q) succeeded, want an unknown key", key)
		}
		if _, err := store.WithOverlay(map[string]string{key: "x"}); err == nil {
			t.Fatalf("WithOverlay(%q) succeeded, want an unknown key", key)
		}
	}
	if err := store.SetModelConfig([]byte(`{"stages":{"plan":["zai/a"]}}`)); err == nil {
		t.Fatal("SetModelConfig accepted a retired stages key")
	}
}

func TestSecretsAreMasked(t *testing.T) {
	store := open(t, t.TempDir())
	const value = "sk-live-0123456789"
	const workValue = "sk-work-00001234"
	if err := store.SetSecret("provider/openai", value); err != nil {
		t.Fatalf("SetSecret err = %v", err)
	}
	got, ok, err := store.Secret("provider/openai")
	if err != nil || !ok || got != value {
		t.Fatalf("Secret = %q, %v, %v", got, ok, err)
	}
	got, ok, err = store.Secret("provider/openai/default")
	if err != nil || !ok || got != value {
		t.Fatalf("Secret(default) = %q, %v, %v", got, ok, err)
	}
	set, hint := store.SecretStatus("provider/openai")
	if !set || hint == value || !strings.HasSuffix(hint, "6789") {
		t.Fatalf("SecretStatus = %v, %q", set, hint)
	}
	if err := store.SetSecret("provider/openai/work", workValue); err != nil {
		t.Fatalf("SetSecret(work) err = %v", err)
	}
	got, ok, err = store.Secret("provider/openai/work")
	if err != nil || !ok || got != workValue {
		t.Fatalf("Secret(work) = %q, %v, %v", got, ok, err)
	}
	set, hint = store.SecretStatus("provider/openai/work")
	if !set || hint == workValue || !strings.HasSuffix(hint, "1234") {
		t.Fatalf("work SecretStatus = %v, %q", set, hint)
	}
	if err := store.SetSecret("brave", "short"); err != nil {
		t.Fatalf("SetSecret err = %v", err)
	}
	set, hint = store.SecretStatus("brave")
	if !set || hint != "set" {
		t.Fatalf("short SecretStatus = %v, %q", set, hint)
	}
	names, err := store.SecretNames()
	if err != nil {
		t.Fatalf("SecretNames err = %v", err)
	}
	wantNames := []string{"provider/openai/default", "provider/openai/work", "brave"}
	if len(names) != len(wantNames) || !slices.Contains(names, wantNames[0]) || !slices.Contains(names, wantNames[1]) || !slices.Contains(names, wantNames[2]) {
		t.Fatalf("SecretNames = %v", names)
	}
	for _, name := range names {
		if strings.HasPrefix(name, "accounts/") {
			t.Fatalf("SecretNames returned the account record %q", name)
		}
	}
	if err := store.DeleteSecret("provider/openai/work"); err != nil {
		t.Fatalf("DeleteSecret(work) err = %v", err)
	}
	if got, ok, err := store.Secret("provider/openai"); err != nil || !ok || got != value {
		t.Fatalf("deleting work touched the default: %q, %v, %v", got, ok, err)
	}
	if err := store.DeleteSecret("provider/openai"); err != nil {
		t.Fatalf("DeleteSecret err = %v", err)
	}
	if set, _ := store.SecretStatus("provider/openai"); set {
		t.Fatal("the secret must be gone")
	}
	for _, name := range []string{"nope", "provider/", "provider/UPPER", "provider/a b", "provider/openai/", "provider/openai/work/extra", "provider/openai/UPPER", "provider/openai/" + strings.Repeat("a", 33)} {
		if err := store.SetSecret(name, "x"); err == nil {
			t.Fatalf("SetSecret(%q) must fail", name)
		}
	}
}

func TestOpenRejectsEmptyDir(t *testing.T) {
	if _, err := settings.Open("  "); err == nil {
		t.Fatal("Open must require an agent dir")
	}
}

func TestConcurrentHandles(t *testing.T) {
	dir := t.TempDir()
	first := open(t, dir)
	second := open(t, dir)
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 25 {
			if err := first.Set("backup.max_mb", strconv.Itoa(i)); err != nil {
				t.Errorf("Set err = %v", err)
				return
			}
		}
	})
	wg.Go(func() {
		for range 25 {
			if _, err := second.Get("backup.max_mb"); err != nil {
				t.Errorf("Get err = %v", err)
				return
			}
			if _, err := second.Entries(); err != nil {
				t.Errorf("Entries err = %v", err)
				return
			}
		}
	})
	wg.Wait()
	if _, err := first.Int("backup.max_mb"); err != nil {
		t.Fatalf("Int err = %v", err)
	}
}

func newStore(t *testing.T) *settings.SessionStore {
	t.Helper()
	return &settings.SessionStore{Dir: filepath.Join(t.TempDir(), "sessions")}
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(line); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func raw(value string) json.RawMessage {
	return json.RawMessage(value)
}

func TestJournalRepairsATornTail(t *testing.T) {
	tests := []struct {
		name string
		tail string
	}{
		{name: "without a newline", tail: `{"type":"block","t":"2026-01-01T00`},
		{name: "invalid json", tail: `{"type":oops}` + "\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newStore(t)
			journal, err := store.Create(t.TempDir(), nil, "title")
			if err != nil {
				t.Fatal(err)
			}
			if err := journal.AppendBlock(raw(`{"kind":"user","text":"first"}`)); err != nil {
				t.Fatal(err)
			}
			path := journal.Path()
			if err := journal.Close(false); err != nil {
				t.Fatal(err)
			}
			appendLine(t, path, tt.tail)
			reopened, log, err := store.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(log.Blocks) != 1 {
				t.Fatalf("blocks = %d, want 1", len(log.Blocks))
			}
			if err := reopened.AppendBlock(raw(`{"kind":"user","text":"second"}`)); err != nil {
				t.Fatal(err)
			}
			if err := reopened.Close(true); err != nil {
				t.Fatal(err)
			}
			log, err = settings.ReadSession(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(log.Blocks) != 2 {
				t.Fatalf("blocks after repair = %d, want 2", len(log.Blocks))
			}
			if !log.Clean {
				t.Fatal("the repaired journal must close cleanly")
			}
		})
	}
}

func TestJournalInterruptedAndClean(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.TurnStart(); err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	log, err := settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if !log.Interrupted {
		t.Fatal("a turn without an end record must be interrupted")
	}
	if !log.Clean {
		t.Fatal("close must be recorded")
	}
}

func TestListFiltersSortsAndReportsInUse(t *testing.T) {
	store := newStore(t)
	cwdA := t.TempDir()
	cwdB := t.TempDir()
	older, err := store.Create(cwdA, nil, "older session")
	if err != nil {
		t.Fatal(err)
	}
	newer, err := store.Create(cwdA, nil, "newer session")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(cwdB, nil, "other session")
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(filepath.Dir(older.Path()), "stray.lock")
	if err := os.WriteFile(stray, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := other.Close(true); err != nil {
		t.Fatal(err)
	}
	if err := older.Close(true); err != nil {
		t.Fatal(err)
	}
	if err := newer.TurnStart(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour)
	if err := os.Chtimes(older.Path(), base, base); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(newer.Path(), base.Add(time.Minute), base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	infos, err := store.List(cwdA, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 || !infos[0].InUse || infos[1].InUse {
		t.Fatalf("in use report = %+v", infos)
	}
	if infos[0].Path != newer.Path() || infos[1].Path != older.Path() {
		t.Fatalf("order = %q, %q", infos[0].Path, infos[1].Path)
	}
	if infos[0].Title != "newer session" || infos[0].Cwd != cwdA || infos[0].Size == 0 {
		t.Fatalf("info = %+v", infos[0])
	}
	all, err := store.List(cwdA, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("all infos = %d, want 3", len(all))
	}
	latest, err := store.Latest(cwdA)
	if err != nil {
		t.Fatal(err)
	}
	if latest == nil || latest.Path != newer.Path() {
		t.Fatalf("latest = %+v", latest)
	}
	empty, err := store.Latest(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if empty != nil {
		t.Fatalf("latest = %+v, want nil", empty)
	}
	if err := newer.Close(true); err != nil {
		t.Fatal(err)
	}
}

func TestListDoesNotCreateLockFiles(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "idle session")
	if err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	// An unlocked journal must be reported as free without the probe taking or
	// creating the lock file: listing is a read-only operation.
	lockPath := path + ".lock"
	if err := os.Remove(lockPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	infos, err := store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].InUse {
		t.Fatalf("infos = %+v, want one idle session", infos)
	}
	latest, err := store.Latest(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if latest == nil || latest.InUse {
		t.Fatalf("latest = %+v, want an idle session", latest)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("List/Latest created the lock file: stat = %v", err)
	}
}

func TestListCapsAt500(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	dir := filepath.Join(store.Dir, "--"+strings.NewReplacer("/", "-", `\`, "-", ":", "").Replace(strings.TrimLeft(cwd, `/\`))+"--")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	header, err := json.Marshal(map[string]any{
		"type":    "header",
		"v":       1,
		"id":      "id",
		"created": time.Now().UTC(),
		"cwd":     cwd,
		"title":   "title",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 510 {
		path := filepath.Join(dir, fmt.Sprintf("session-%03d.jsonl", i))
		if err := os.WriteFile(path, append(header, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	infos, err := store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 500 {
		t.Fatalf("infos = %d, want 500", len(infos))
	}
}

func TestJournalSetNameTruncates(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "short")
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", 200)
	if err := journal.SetName(long); err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(false); err != nil {
		t.Fatal(err)
	}
	log, err := settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(log.Header.Title)) != 120 {
		t.Fatalf("title length = %d, want 120", len([]rune(log.Header.Title)))
	}
}

type repeatableFlag []string

func (r *repeatableFlag) String() string {
	return strings.Join(*r, ",")
}

func (r *repeatableFlag) Set(value string) error {
	*r = append(*r, value)
	return nil
}

func startupFlags() (*flag.FlagSet, *repeatableFlag) {
	fs := flag.NewFlagSet("startup", flag.ContinueOnError)
	fs.String("addr", "", "listen address")
	fs.String("agy", "", "path to the agy binary")
	fs.String("model", "", "default model")
	fs.String("effort", "", "default effort level")
	fs.Duration("permission-timeout", 0, "permission response timeout")
	fs.Duration("cancel-grace", 0, "cancel grace period")
	fs.Bool("fs", false, "advertise file system capabilities")
	fs.String("log-level", "", "log level")
	dirs := &repeatableFlag{}
	fs.Var(dirs, "add-dir", "additional working directory (repeatable)")
	return fs, dirs
}

func TestOverlayIgnoresUnmappedAndUnvisitedFlags(t *testing.T) {
	fs, _ := startupFlags()
	fs.Bool("verbose", false, "unmapped")
	if err := fs.Parse([]string{"--verbose"}); err != nil {
		t.Fatal(err)
	}
	if overlay := settings.Overlay(fs, settings.StartupMapping()); len(overlay) != 0 {
		t.Fatalf("overlay = %v, want empty", overlay)
	}
	if overlay := settings.Overlay(nil, settings.StartupMapping()); len(overlay) != 0 {
		t.Fatalf("nil flag set overlay = %v, want empty", overlay)
	}
}

func TestFlagOverlayPrecedence(t *testing.T) {
	base := open(t, t.TempDir())
	if err := base.Set("agy.path", "/db-agy"); err != nil {
		t.Fatal(err)
	}
	if err := base.Set("add_dirs", "/db-dir"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		args   []string
		key    string
		want   string
		source settings.Source
	}{
		{name: "default", key: "default.effort", want: "", source: settings.SourceDefault},
		{name: "default addr", key: "web.addr", want: "127.0.0.1:7878", source: settings.SourceDefault},
		{name: "db", key: "agy.path", want: "/db-agy", source: settings.SourceDB},
		{name: "flag", key: "agy.path", args: []string{"--agy", "/flag-agy"}, want: "/flag-agy", source: settings.SourceFlag},
		{name: "db list", key: "add_dirs", want: `["/db-dir"]`, source: settings.SourceDB},
		{name: "flag list", key: "add_dirs", args: []string{"--add-dir", "/flag-dir"}, want: `["/flag-dir"]`, source: settings.SourceFlag},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs, _ := startupFlags()
			if err := fs.Parse(tc.args); err != nil {
				t.Fatal(err)
			}
			store, err := base.WithOverlay(settings.Overlay(fs, settings.StartupMapping()))
			if err != nil {
				t.Fatal(err)
			}
			entry, err := store.Get(tc.key)
			if err != nil {
				t.Fatal(err)
			}
			if entry.Value != tc.want {
				t.Fatalf("%s = %q, want %q", tc.key, entry.Value, tc.want)
			}
			if entry.Source != tc.source {
				t.Fatalf("%s source = %s, want %s", tc.key, entry.Source, tc.source)
			}
		})
	}
	if err := base.Set("agy.path", "/other-agy"); err != nil {
		t.Fatal(err)
	}
	entry, err := base.Get("agy.path")
	if err != nil {
		t.Fatal(err)
	}
	if entry.Value != "/other-agy" {
		t.Fatalf("the db value changed to %q, want /other-agy", entry.Value)
	}
}

func TestOverlayRejectsUnknownKeys(t *testing.T) {
	store := open(t, t.TempDir())
	if _, err := store.WithOverlay(map[string]string{"bogus": "x"}); err == nil {
		t.Fatal("expected an unknown key error")
	}
}

func TestEnvFuncPrefersTheBraveSecret(t *testing.T) {
	store := open(t, t.TempDir())
	base := func(key string) string {
		if key == toolloop.WebBraveKeyEnv {
			return "env-brave"
		}
		return "env-" + key
	}
	env := settings.EnvFunc(store, base)
	if got := env(toolloop.WebBraveKeyEnv); got != "env-brave" {
		t.Fatalf("brave = %q, want the environment fallback", got)
	}
	if got := env("OTHER"); got != "env-OTHER" {
		t.Fatalf("OTHER = %q, want the environment fallback", got)
	}
	if err := store.SetSecret(settings.SecretBrave, "  db-brave\n"); err != nil {
		t.Fatal(err)
	}
	if got := env(toolloop.WebBraveKeyEnv); got != "db-brave" {
		t.Fatalf("brave = %q, want the trimmed secret", got)
	}
	if got := settings.EnvFunc(nil, base)(toolloop.WebBraveKeyEnv); got != "env-brave" {
		t.Fatalf("nil store brave = %q, want the environment fallback", got)
	}
}

func TestSkillRootsAreOnlyTheOnesSet(t *testing.T) {
	store := open(t, t.TempDir())
	if roots := store.SkillRoots(); roots != nil {
		t.Fatalf("roots = %v, want none so that the defaults apply", roots)
	}
	extra := t.TempDir()
	if err := store.Set("skills.roots", extra); err != nil {
		t.Fatal(err)
	}
	if roots := store.SkillRoots(); len(roots) != 1 || roots[0] != extra {
		t.Fatalf("roots = %v, want [%s]", roots, extra)
	}
}

func TestSkillAllowlist(t *testing.T) {
	store := open(t, t.TempDir())
	if got := store.SkillAllowlist(); got != nil {
		t.Fatalf("allowlist = %v, want nil for every skill", got)
	}
	if err := store.Set("skills.enabled", "golang, react"); err != nil {
		t.Fatal(err)
	}
	got := store.SkillAllowlist()
	if len(got) != 2 || got[0] != "golang" || got[1] != "react" {
		t.Fatalf("allowlist = %v, want [golang react]", got)
	}
}

func newCatalogService(t *testing.T, baseURL, envName string) *settings.ConfigService {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	if baseURL != "" {
		doc := fmt.Sprintf(`{"providers":{"testp":{"baseURL":%q,"apiKeyEnv":%q}}}`, baseURL, envName)
		if err := store.SetModelConfig([]byte(doc)); err != nil {
			t.Fatalf("model config: %v", err)
		}
	}
	s := settings.NewConfigService(store, t.TempDir(), t.TempDir(), nil)
	s.Getenv = func(name string) string {
		if envName != "" && name == envName {
			return "sk-test"
		}
		return ""
	}
	return s
}

func TestCatalogListsConfiguredProviders(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/models" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer sk-test" {
			t.Errorf("authorization = %q", got)
		}
		_, _ = fmt.Fprint(w, `{"data":[{"id":"beta"},{"id":"alpha"}]}`)
	}))
	defer server.Close()
	s := newCatalogService(t, server.URL, "TESTP_KEY")
	models, err := s.Catalog(t.Context())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	want := []string{"testp/alpha", "testp/beta"}
	if !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
	for _, model := range models {
		if model.Provider != "testp" {
			t.Fatalf("provider = %q", model.Provider)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestCatalogReportsProviderFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	s := newCatalogService(t, server.URL, "TESTP_KEY")
	models, err := s.Catalog(t.Context())
	if err == nil {
		t.Fatalf("Catalog succeeded with models %v", models)
	}
	if !strings.Contains(err.Error(), "testp") {
		t.Fatalf("error = %v", err)
	}
}

func statusOf(t *testing.T, statuses []settings.ProviderStatus, name string) settings.ProviderStatus {
	t.Helper()
	for _, status := range statuses {
		if status.Name == name {
			return status
		}
	}
	t.Fatalf("provider %s is missing from %v", name, statuses)
	return settings.ProviderStatus{}
}

func TestLoginLogoutRoundTrip(t *testing.T) {
	s := newService(t)
	if err := s.Login("zai", "  sk-test-value  "); err != nil {
		t.Fatalf("Login: %v", err)
	}
	ok, hint := s.Store.SecretStatus(settings.ProviderSecretName("zai"))
	if !ok || hint == "" {
		t.Fatalf("stored secret = %v %q", ok, hint)
	}
	value, found, err := s.Store.Secret(settings.ProviderSecretName("zai"))
	if err != nil || !found || value != "sk-test-value" {
		t.Fatalf("secret = %q %v %v", value, found, err)
	}
	if err := s.Login("zai", "   "); err == nil {
		t.Fatal("Login accepted an empty key")
	}
	if err := s.Login("not-a-provider", "key"); err == nil {
		t.Fatal("Login accepted an unknown provider")
	}
	if err := s.Store.SetSecret(settings.AccountSecretName("zai", "work"), "sk-work-value"); err != nil {
		t.Fatalf("SetSecret work: %v", err)
	}
	if accounts, err := s.Store.Accounts("zai"); err != nil || !slices.Equal(accounts, []string{"default", "work"}) {
		t.Fatalf("accounts = %v, %v", accounts, err)
	}
	if err := s.Logout("zai"); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	for _, slug := range []string{"default", "work"} {
		if ok, _ := s.Store.SecretStatus(settings.AccountSecretName("zai", slug)); ok {
			t.Fatalf("Logout kept account %s", slug)
		}
	}
	if accounts, err := s.Store.Accounts("zai"); err != nil || len(accounts) != 0 {
		t.Fatalf("accounts after logout = %v, %v", accounts, err)
	}
}

func TestStoredProviders(t *testing.T) {
	s := newService(t)
	if err := s.Login("zai", "one"); err != nil {
		t.Fatalf("Login zai: %v", err)
	}
	if err := s.Login("openai", "two"); err != nil {
		t.Fatalf("Login openai: %v", err)
	}
	if err := s.Store.SetSecret(settings.AccountSecretName("zai", "work"), "three"); err != nil {
		t.Fatalf("SetSecret zai/work: %v", err)
	}
	names, err := s.StoredProviders()
	if err != nil {
		t.Fatalf("StoredProviders: %v", err)
	}
	if !slices.Equal(names, []string{"openai", "zai"}) {
		t.Fatalf("stored providers = %v", names)
	}
}

func TestProvidersReportSources(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	if err := store.SetSecret(settings.ProviderSecretName("zai"), "secret-value"); err != nil {
		t.Fatalf("set secret: %v", err)
	}
	if err := store.SetSecret(settings.AccountSecretName("zai", "work"), "work-value"); err != nil {
		t.Fatalf("set work secret: %v", err)
	}
	if err := store.SetDefaultAccount("zai", "work"); err != nil {
		t.Fatalf("set default account: %v", err)
	}
	if err := store.DeleteSecret(settings.AccountSecretName("zai", "default")); err != nil {
		t.Fatalf("delete old default account: %v", err)
	}
	agentDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(agentDir, "keys"), 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	if err := os.WriteFile(filepath.Join(agentDir, "keys", "deepseek"), []byte("file-key"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	s := settings.NewConfigService(store, agentDir, t.TempDir(), nil)
	s.Getenv = func(name string) string {
		if name == "OPENAI_API_KEY" {
			return "env-key"
		}
		return ""
	}
	statuses, err := s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	cases := []struct {
		name   string
		source string
		env    string
	}{
		{"zai", "secret", "ZAI_API_KEY"},
		{"openai", "env", "OPENAI_API_KEY"},
		{"deepseek", "file", "DEEPSEEK_API_KEY"},
	}
	for _, tc := range cases {
		status := statusOf(t, statuses, tc.name)
		if status.Source != tc.source || !status.Configured {
			t.Fatalf("%s status = %+v, want source %s", tc.name, status, tc.source)
		}
		if status.EnvVar != tc.env {
			t.Fatalf("%s env = %q, want %q", tc.name, status.EnvVar, tc.env)
		}
	}
	if status := statusOf(t, statuses, "openrouter"); status.Configured || status.Source != "" {
		t.Fatalf("openrouter status = %+v, want unconfigured", status)
	}
	names := make([]string, 0, len(statuses))
	for _, status := range statuses {
		names = append(names, status.Name)
	}
	if !slices.IsSorted(names) {
		t.Fatalf("providers are not sorted: %v", names)
	}
}

func TestSaveACPProvider(t *testing.T) {
	s := newService(t)
	s.LookPath = func(command string) (string, error) {
		if command == "claude-code-acp" {
			return "/usr/local/bin/claude-code-acp", nil
		}
		return "", os.ErrNotExist
	}
	if err := s.SaveACPProvider("claude", "claude-code-acp", []string{" --acp ", ""}, []string{"ANTHROPIC_API_KEY"}, []string{" sonnet ", "opus"}); err != nil {
		t.Fatalf("SaveACPProvider: %v", err)
	}
	statuses, err := s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	status := statusOf(t, statuses, "claude")
	if status.Kind != "acp" || status.Command != "claude-code-acp" {
		t.Fatalf("claude status = %+v", status)
	}
	if !slices.Equal(status.Args, []string{"--acp"}) {
		t.Fatalf("claude args = %v", status.Args)
	}
	if !slices.Equal(status.Models, []string{"sonnet", "opus"}) {
		t.Fatalf("claude models = %v", status.Models)
	}
	if status.Source != "command" || !status.Configured {
		t.Fatalf("claude source = %q configured = %v", status.Source, status.Configured)
	}

	cfg, err := s.Store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	provider, ok := cfg.Providers["claude"]
	if !ok {
		t.Fatalf("claude provider missing from %v", cfg.Providers)
	}
	if provider.Kind != "acp" || provider.Command != "claude-code-acp" || !slices.Equal(provider.Env, []string{"ANTHROPIC_API_KEY"}) {
		t.Fatalf("stored claude provider = %+v", provider)
	}

	if err := s.SaveACPProvider("bad/name", "cmd", nil, nil, nil); err == nil {
		t.Fatal("SaveACPProvider accepted a name with a path separator")
	}
	if err := s.SaveACPProvider("blank", "  ", nil, nil, nil); err == nil {
		t.Fatal("SaveACPProvider accepted an empty command")
	}

	s.LookPath = func(string) (string, error) { return "", os.ErrNotExist }
	statuses, err = s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	status = statusOf(t, statuses, "claude")
	if status.Configured || status.Source != "" {
		t.Fatalf("missing command status = %+v", status)
	}

	if err := s.DeleteProvider("claude"); err != nil {
		t.Fatalf("DeleteProvider: %v", err)
	}
	if err := s.DeleteProvider("claude"); err == nil {
		t.Fatal("DeleteProvider removed an unknown provider twice")
	}
	cfg, err = s.Store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if _, ok := cfg.Providers["claude"]; ok {
		t.Fatal("DeleteProvider kept the provider")
	}
}

func newService(t *testing.T) *settings.ConfigService {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	return settings.NewConfigService(store, t.TempDir(), t.TempDir(), nil)
}

func topOf(t *testing.T, s *settings.ConfigService) map[string]json.RawMessage {
	t.Helper()
	doc, err := s.Store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("model config doc: %v", err)
	}
	top := map[string]json.RawMessage{}
	if len(doc) == 0 {
		return top
	}
	if err := json.Unmarshal(doc, &top); err != nil {
		t.Fatalf("decode model config: %v", err)
	}
	return top
}

func TestResetChainRestoresInheritance(t *testing.T) {
	s := newService(t)
	if err := s.SetChain("primary", []string{"zai/a"}); err != nil {
		t.Fatalf("SetChain primary: %v", err)
	}
	if err := s.SetChain("reviewer", []string{"zai/b"}); err != nil {
		t.Fatalf("SetChain reviewer: %v", err)
	}
	if err := s.ResetChain("reviewer"); err != nil {
		t.Fatalf("ResetChain: %v", err)
	}
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	for _, slot := range slots {
		if slot.Name != "reviewer" {
			continue
		}
		if !slot.Default || len(slot.List) != 0 {
			t.Fatalf("reviewer slot = %+v, want an empty inherited default", slot)
		}
		return
	}
	t.Fatal("Chains did not report the reviewer slot")
}

func TestSetChainRejectsInvalidAssignments(t *testing.T) {
	s := newService(t)
	cases := []struct {
		name string
		slot string
		list []string
	}{
		{"unknown role", "boss", []string{"zai/a"}},
		{"legacy stage name", "research", []string{"zai/a"}},
		{"missing id", "primary", []string{"zai/"}},
		{"missing provider", "primary", []string{"/a"}},
		{"whitespace", "primary", []string{"zai/a b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.SetChain(tc.slot, tc.list); err == nil {
				t.Fatalf("SetChain accepted %q %v", tc.slot, tc.list)
			}
		})
	}
	for _, name := range []string{"boss", "research"} {
		if err := s.ResetChain(name); err == nil {
			t.Fatalf("ResetChain accepted %q", name)
		}
	}
}

func TestResetAllChains(t *testing.T) {
	s := newService(t)
	if err := s.Store.SetModelConfig([]byte(`{"roles":{"primary":["zai/a"]}}`)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	if err := s.ResetAllChains(); err != nil {
		t.Fatalf("ResetAllChains: %v", err)
	}
	top := topOf(t, s)
	if _, ok := top["roles"]; ok {
		t.Fatal("ResetAllChains kept roles")
	}
}

func TestSetAndUnsetRejectUnknownKeys(t *testing.T) {
	s := newService(t)
	if err := s.Set("log.level", "warn"); err != nil {
		t.Fatalf("Set log.level: %v", err)
	}
	if err := s.Unset("log.level"); err != nil {
		t.Fatalf("Unset log.level: %v", err)
	}
	if err := s.Set("bogus", "x"); err == nil {
		t.Fatal("Set accepted an unknown key")
	}
	if err := s.Unset("bogus"); err == nil {
		t.Fatal("Unset accepted an unknown key")
	}
}

func catalogOf(t *testing.T, provider string, handler http.HandlerFunc) []settings.ConfigModel {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	store := open(t, t.TempDir())
	doc := fmt.Sprintf(`{"providers":{%q:{"baseURL":%q,"apiKeyEnv":"THE_KEY"}}}`, provider, server.URL)
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	s := settings.NewConfigService(store, t.TempDir(), t.TempDir(), nil)
	s.Getenv = func(name string) string {
		if name == "THE_KEY" {
			return "sk-test"
		}
		return ""
	}
	models, err := s.Catalog(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return models
}

func TestAProviderThatListsNoModelsHasThoseOfModelsDev(t *testing.T) {
	models := catalogOf(t, "minimax", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) })
	if len(models) == 0 || models[0].Provider != "minimax" || models[0].Name == "" {
		t.Fatalf("models = %+v", models)
	}
}

func TestClaudeOAuthFallsBackToModelsDevEvenWhenListingIsRefused(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("HTTP %d", status), func(t *testing.T) {
			models := catalogOf(t, spec.ProviderClaudeOAuth, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
			})
			want := modelsdev.Default().Chat(spec.ProviderClaudeOAuth)
			if len(want) == 0 {
				t.Fatal("models.dev knows no claude-oauth models")
			}
			ids := make([]string, 0, len(models))
			for _, model := range models {
				ids = append(ids, model.ID)
				if model.Provider != spec.ProviderClaudeOAuth {
					t.Fatalf("provider = %q, want %q", model.Provider, spec.ProviderClaudeOAuth)
				}
				if model.Name == "" {
					t.Fatalf("model %s has no name from models.dev", model.ID)
				}
			}
			for _, id := range want {
				if !slices.Contains(ids, spec.ProviderClaudeOAuth+"/"+id) {
					t.Fatalf("ids = %v, missing models.dev's %s", ids, id)
				}
			}
		})
	}
}

func TestClaudeOAuthLiveListingWinsOverModelsDev(t *testing.T) {
	models := catalogOf(t, spec.ProviderClaudeOAuth, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":[{"id":"claude-live-only"}]}`)
	})
	if len(models) != 1 || models[0].ID != spec.ProviderClaudeOAuth+"/claude-live-only" || models[0].Provider != spec.ProviderClaudeOAuth {
		t.Fatalf("models = %+v, want only the live claude-live-only", models)
	}
}

func TestAForbiddenAPIKeyProviderStillReportsTheFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	store := open(t, t.TempDir())
	doc := fmt.Sprintf(`{"providers":{"anthropic":{"baseURL":%q,"apiKeyEnv":"THE_KEY"}}}`, server.URL)
	if err := store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatal(err)
	}
	s := settings.NewConfigService(store, t.TempDir(), t.TempDir(), nil)
	s.Getenv = func(name string) string {
		if name == "THE_KEY" {
			return "sk-test"
		}
		return ""
	}
	models, err := s.Catalog(t.Context())
	if err == nil || !strings.Contains(err.Error(), "anthropic: HTTP 403") {
		t.Fatalf("Catalog = %v, %v, want the anthropic HTTP 403 failure", models, err)
	}
}

func TestModelsThatCannotTalkAreLeftOut(t *testing.T) {
	models := catalogOf(t, "groq", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"data":[{"id":"whisper-large-v3"},{"id":"llama-3.3-70b-versatile"},{"id":"brand-new"}]}`)
	})
	var ids []string
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	if !slices.Equal(ids, []string{"groq/brand-new", "groq/llama-3.3-70b-versatile"}) {
		t.Fatalf("ids = %v", ids)
	}
}

func TestTheModelConfigFollowsTheStoredDocument(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["zai/a"]}}`)); err != nil {
		t.Fatal(err)
	}
	first, err := store.ModelConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := first.Chain(spec.Primary); len(got) != 1 || got[0] != "zai/a" {
		t.Fatalf("primary = %v", got)
	}
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["zai/b"]}}`)); err != nil {
		t.Fatal(err)
	}
	second, err := store.ModelConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := second.Chain(spec.Primary); len(got) != 1 || got[0] != "zai/b" {
		t.Fatalf("primary after the change = %v", got)
	}
}

func TestAnotherProcessChangingTheModelConfigIsSeen(t *testing.T) {
	dir := t.TempDir()
	daemon := open(t, dir)
	if _, err := daemon.ModelConfig(); err != nil {
		t.Fatal(err)
	}
	if err := open(t, dir).SetModelConfig([]byte(`{"roles":{"primary":["zai/c"]}}`)); err != nil {
		t.Fatal(err)
	}
	cfg, err := daemon.ModelConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Chain(spec.Primary); len(got) != 1 || got[0] != "zai/c" {
		t.Fatalf("primary = %v", got)
	}
}
