package settings_test

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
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
		{"web.max_runs", "4", "4"},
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
	if err := store.Set("web.max_runs", "7"); err != nil {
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
	if got, err := store.Int("web.max_runs"); err != nil || got != 7 {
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
	if got, err := store.String("default.model"); err != nil || got != "" {
		t.Fatalf("String = %q, %v", got, err)
	}
	if _, err := store.Int("agy.path"); err == nil {
		t.Fatal("Int on a string key must fail")
	}
}

func TestAgyLifecycleDefaults(t *testing.T) {
	store := open(t, t.TempDir())
	for _, tc := range []struct{ key, want string }{
		{"agy.auto_install", "true"},
		{"agy.auto_update", "true"},
		{"agy.update_interval", "24h0m0s"},
		{"agy.retry_interval", "15m0s"},
		{"agy.install_base_url", ""},
	} {
		entry, err := store.Get(tc.key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", tc.key, err)
		}
		if entry.Value != tc.want || entry.Source != settings.SourceDefault {
			t.Fatalf("%s default = %+v, want %q from default", tc.key, entry, tc.want)
		}
	}
	if got, err := store.Bool("agy.auto_install"); err != nil || !got {
		t.Fatalf("Bool(agy.auto_install) = %v, %v, want true", got, err)
	}
	if got, err := store.Bool("agy.auto_update"); err != nil || !got {
		t.Fatalf("Bool(agy.auto_update) = %v, %v, want true", got, err)
	}
	if got, err := store.Duration("agy.update_interval"); err != nil || got != 24*time.Hour {
		t.Fatalf("Duration(agy.update_interval) = %v, %v, want 24h", got, err)
	}
	if got, err := store.Duration("agy.retry_interval"); err != nil || got != 15*time.Minute {
		t.Fatalf("Duration(agy.retry_interval) = %v, %v, want 15m", got, err)
	}
	if got, err := store.String("agy.install_base_url"); err != nil || got != "" {
		t.Fatalf("String(agy.install_base_url) = %q, %v, want empty", got, err)
	}
}

func TestAgyLifecycleParsing(t *testing.T) {
	store := open(t, t.TempDir())
	for _, tc := range []struct{ key, raw, want string }{
		{"agy.auto_install", " FALSE ", "false"},
		{"agy.auto_update", "0", "false"},
		{"agy.update_interval", "0s", "0s"},
		{"agy.update_interval", "90m", "1h30m0s"},
		{"agy.retry_interval", "0s", "0s"},
		{"agy.retry_interval", " 5m ", "5m0s"},
		{"agy.install_base_url", "  https://example.test/cli  ", "https://example.test/cli"},
	} {
		if err := store.Set(tc.key, tc.raw); err != nil {
			t.Fatalf("Set(%q, %q) err = %v", tc.key, tc.raw, err)
		}
		entry, err := store.Get(tc.key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", tc.key, err)
		}
		if entry.Value != tc.want || entry.Source != settings.SourceDB {
			t.Fatalf("%s = %+v, want %q from db", tc.key, entry, tc.want)
		}
	}
	if got, err := store.Duration("agy.update_interval"); err != nil || got != 90*time.Minute {
		t.Fatalf("Duration(agy.update_interval) = %v, %v, want 1h30m", got, err)
	}
	if got, err := store.Duration("agy.retry_interval"); err != nil || got != 5*time.Minute {
		t.Fatalf("Duration(agy.retry_interval) = %v, %v, want 5m", got, err)
	}
	if got, err := store.String("agy.install_base_url"); err != nil || got != "https://example.test/cli" {
		t.Fatalf("String(agy.install_base_url) = %q, %v, want the trimmed override", got, err)
	}
	if got, err := store.Bool("agy.auto_update"); err != nil || got {
		t.Fatalf("Bool(agy.auto_update) = %v, %v, want false", got, err)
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

func TestAgyLifecycleKeysAreLocalOnly(t *testing.T) {
	for _, key := range []string{"agy.auto_install", "agy.auto_update", "agy.update_interval", "agy.retry_interval", "agy.install_base_url"} {
		def, ok := settings.Lookup(key)
		if !ok {
			t.Fatalf("%q is not registered", key)
		}
		if def.RemoteWritable {
			t.Fatalf("%q must not be writable from a remote client", key)
		}
		if def.Apply != settings.ApplyRestart {
			t.Fatalf("%q apply = %v, want restart", key, def.Apply)
		}
	}
	def, ok := settings.Lookup("agy.update_interval")
	if !ok || def.Kind != settings.KindDuration {
		t.Fatalf("agy.update_interval = %+v, want a duration", def)
	}
	if retry, ok := settings.Lookup("agy.retry_interval"); !ok || retry.Kind != settings.KindDuration {
		t.Fatalf("agy.retry_interval = %+v, want a duration", retry)
	}
	if base, ok := settings.Lookup("agy.install_base_url"); !ok || base.Kind != settings.KindString {
		t.Fatalf("agy.install_base_url = %+v, want a string", base)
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
		{"web.max_runs", "many"},
		{"web.max_runs", "-2"},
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

func TestDefaultsAndUnset(t *testing.T) {
	store := open(t, t.TempDir())
	entry, err := store.Get("web.addr")
	if err != nil {
		t.Fatalf("Get err = %v", err)
	}
	if entry.Value != "127.0.0.1:7878" || entry.Source != settings.SourceDefault {
		t.Fatalf("default = %+v", entry)
	}
	if err := store.Set("web.addr", "0.0.0.0:9000"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if err := store.Unset("web.addr"); err != nil {
		t.Fatalf("Unset err = %v", err)
	}
	entry, err = store.Get("web.addr")
	if err != nil {
		t.Fatalf("Get err = %v", err)
	}
	if entry.Source != settings.SourceDefault {
		t.Fatalf("after unset = %+v", entry)
	}
	items, err := store.List("add_dirs")
	if err != nil {
		t.Fatalf("List err = %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("empty list default = %v", items)
	}
}

func TestOverlayPrecedence(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.Set("log.level", "warn"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	overlay, err := store.WithOverlay(map[string]string{"log.level": "debug", "web.max_runs": "3"})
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

func TestSecondHandleSeesWrites(t *testing.T) {
	dir := t.TempDir()
	first := open(t, dir)
	if err := first.Set("default.effort", "high"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	second := open(t, dir)
	value, err := second.String("default.effort")
	if err != nil {
		t.Fatalf("String err = %v", err)
	}
	if value != "high" {
		t.Fatalf("second handle = %q", value)
	}
}

func TestDeprecatedKeysAreIgnored(t *testing.T) {
	dir := t.TempDir()
	db, err := basepkg.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *basepkg.Tx) error {
		rows := map[string]string{
			"driver":         "acp",
			"driver.command": "npx agent",
			"default.model":  "zai/glm-5.4",
			"models.cycle":   `["zai/a"]`,
		}
		for key, value := range rows {
			if err := tx.Put("values", key, []byte(value)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed legacy rows: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	store := open(t, dir)
	for _, key := range []string{"driver", "driver.command", "default.model", "models.cycle"} {
		if !settings.Deprecated(key) {
			t.Fatalf("%q must be reported as deprecated", key)
		}
		entry, err := store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v, want stale rows to be readable", key, err)
		}
		if entry.Value != "" || entry.Source != settings.SourceDefault {
			t.Fatalf("Get(%q) = %+v, want a stale row ignored", key, entry)
		}
	}
	if err := store.Set("driver", "api"); err != nil {
		t.Fatalf("Set on a deprecated key err = %v, want it ignored", err)
	}
	if err := store.Unset("driver.command"); err != nil {
		t.Fatalf("Unset on a deprecated key err = %v", err)
	}
	entries, err := store.Entries()
	if err != nil {
		t.Fatalf("Entries err = %v", err)
	}
	for _, entry := range entries {
		if settings.Deprecated(entry.Key) {
			t.Fatalf("Entries listed the deprecated key %q", entry.Key)
		}
	}
	if _, err := store.WithOverlay(map[string]string{"driver": "api"}); err != nil {
		t.Fatalf("WithOverlay with a deprecated key err = %v, want it ignored", err)
	}
}

func TestSecretsAreMasked(t *testing.T) {
	store := open(t, t.TempDir())
	const value = "sk-live-0123456789"
	if err := store.SetSecret("provider/openai", value); err != nil {
		t.Fatalf("SetSecret err = %v", err)
	}
	got, ok, err := store.Secret("provider/openai")
	if err != nil || !ok || got != value {
		t.Fatalf("Secret = %q, %v, %v", got, ok, err)
	}
	set, hint := store.SecretStatus("provider/openai")
	if !set || hint == value || !strings.HasSuffix(hint, "6789") {
		t.Fatalf("SecretStatus = %v, %q", set, hint)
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
	if len(names) != 2 {
		t.Fatalf("SecretNames = %v", names)
	}
	if err := store.DeleteSecret("provider/openai"); err != nil {
		t.Fatalf("DeleteSecret err = %v", err)
	}
	if set, _ := store.SecretStatus("provider/openai"); set {
		t.Fatal("the secret must be gone")
	}
	for _, name := range []string{"nope", "provider/", "provider/UPPER", "provider/a b"} {
		if err := store.SetSecret(name, "x"); err == nil {
			t.Fatalf("SetSecret(%q) must fail", name)
		}
	}
}

func TestSetModelConfig(t *testing.T) {
	store := open(t, t.TempDir())
	doc := []byte(`{"roles":{"scout":["zai/custom-flash"]}}`)
	if err := store.SetModelConfig(doc); err != nil {
		t.Fatalf("SetModelConfig err = %v", err)
	}
	stored, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc err = %v", err)
	}
	if string(stored) != string(doc) {
		t.Fatalf("ModelConfigDoc = %s", stored)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig err = %v", err)
	}
	if len(cfg.Chain(spec.Scout)) != 1 {
		t.Fatalf("ModelConfig = %+v", cfg)
	}
	if err := store.SetModelConfig([]byte(`{"bogus":1}`)); err == nil {
		t.Fatal("SetModelConfig must validate")
	}
	if err := store.SetModelConfig([]byte(`{"roles":{"nope":["zai/a"]}}`)); err == nil {
		t.Fatal("SetModelConfig must validate roles")
	}
	stored, err = store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc err = %v", err)
	}
	if string(stored) != string(doc) {
		t.Fatalf("a rejected doc was written: %s", stored)
	}
	if err := store.SetModelConfig(nil); err != nil {
		t.Fatalf("SetModelConfig(nil) err = %v", err)
	}
	cfg, err = store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig err = %v", err)
	}
	if len(cfg.Roles) != 0 {
		t.Fatalf("a cleared doc must be empty: %+v", cfg)
	}
}

func TestFileMode(t *testing.T) {
	dir := t.TempDir()
	open(t, dir)
	info, err := os.Stat(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("stat err = %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o600 {
		t.Fatalf("mode = %04o, want 0600", perm)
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
			if err := first.Set("web.max_runs", strconv.Itoa(i)); err != nil {
				t.Errorf("Set err = %v", err)
				return
			}
		}
	})
	wg.Go(func() {
		for range 25 {
			if _, err := second.Get("web.max_runs"); err != nil {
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
	if _, err := first.Int("web.max_runs"); err != nil {
		t.Fatalf("Int err = %v", err)
	}
}

func TestQueueDeliveryModeSettings(t *testing.T) {
	store := open(t, t.TempDir())
	for _, key := range []string{"queue.steeringMode", "queue.followUpMode"} {
		entry, err := store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", key, err)
		}
		if entry.Value != "one-at-a-time" || entry.Source != settings.SourceDefault {
			t.Fatalf("%s default = %+v, want one-at-a-time from default", key, entry)
		}
		if err := store.Set(key, "all"); err != nil {
			t.Fatalf("Set(%q, all) err = %v", key, err)
		}
		entry, err = store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", key, err)
		}
		if entry.Value != "all" || entry.Source != settings.SourceDB {
			t.Fatalf("%s = %+v, want all from db", key, entry)
		}
		if err := store.Set(key, "bogus"); err == nil {
			t.Fatalf("Set(%q, bogus) must fail", key)
		}
		entry, err = store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", key, err)
		}
		if entry.Value != "all" {
			t.Fatalf("%s = %q after a rejected write, want all", key, entry.Value)
		}
		if err := store.Unset(key); err != nil {
			t.Fatalf("Unset(%q) err = %v", key, err)
		}
		entry, err = store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q) err = %v", key, err)
		}
		if entry.Value != "one-at-a-time" || entry.Source != settings.SourceDefault {
			t.Fatalf("%s after unset = %+v, want the default", key, entry)
		}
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

func TestJournalRoundTrip(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	journal, err := store.Create(cwd, []string{"/tmp/add"}, "Ship the parser rewrite")
	if err != nil {
		t.Fatal(err)
	}
	if journal.ID() == "" || journal.Path() == "" {
		t.Fatalf("journal = %+v", journal)
	}
	if err := journal.AppendBlock(raw(`{"kind":"user","text":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(raw(`{"kind":"notice","text":"hello","level":"info"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendCheckpoint(raw(`{"sessionId":"session-1","stage":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.TurnStart(); err != nil {
		t.Fatal(err)
	}
	if err := journal.TurnEnd(); err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	if err := journal.Err(); err != nil {
		t.Fatal(err)
	}
	log, err := settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if log.Header.ID != journal.ID() || log.Header.Cwd != cwd {
		t.Fatalf("header = %+v", log.Header)
	}
	if log.Header.Title != "Ship the parser rewrite" {
		t.Fatalf("title = %q", log.Header.Title)
	}
	if len(log.Header.AddDirs) != 1 || log.Header.AddDirs[0] != "/tmp/add" {
		t.Fatalf("add dirs = %v", log.Header.AddDirs)
	}
	if len(log.Blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(log.Blocks))
	}
	if !strings.Contains(string(log.Blocks[0]), `"user"`) {
		t.Fatalf("block = %s", log.Blocks[0])
	}
	if !strings.Contains(string(log.Checkpoint), "session-1") {
		t.Fatalf("checkpoint = %s", log.Checkpoint)
	}
	if log.Interrupted {
		t.Fatal("a finished turn must not be interrupted")
	}
	if !log.Clean {
		t.Fatal("a clean close must be recorded")
	}
	reopened, _, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.AppendBlock(raw(`{"kind":"user","text":"more"}`)); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(false); err != nil {
		t.Fatal(err)
	}
	log, err = settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Blocks) != 3 {
		t.Fatalf("blocks after reopen = %d, want 3", len(log.Blocks))
	}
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

func TestJournalSecondOpenIsInUse(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
		t.Fatal(err)
	}
	path := journal.Path()
	if _, _, err := store.Open(path); !errors.Is(err, settings.ErrSessionInUse) {
		t.Fatalf("open error = %v, want ErrInUse", err)
	}
	if _, _, err := store.Open(path); !errors.Is(err, basepkg.ErrLocked) {
		t.Fatalf("wrapped error = %v, want filelock.ErrLocked", err)
	}
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	reopened, _, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(true); err != nil {
		t.Fatal(err)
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

func TestJournalCloseDrainsAppends(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		if err := journal.AppendBlock(raw(`{"kind":"assistant","text":"` + string(rune('a'+i%26)) + `"}`)); err != nil {
			t.Fatal(err)
		}
	}
	path := journal.Path()
	if err := journal.Close(true); err != nil {
		t.Fatal(err)
	}
	log, err := settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(log.Blocks) != 200 {
		t.Fatalf("blocks = %d, want 200", len(log.Blocks))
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

func TestJournalCleanReflectsLastClose(t *testing.T) {
	store := newStore(t)
	journal, err := store.Create(t.TempDir(), nil, "title")
	if err != nil {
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
	if !log.Clean {
		t.Fatal("a clean close must be recorded")
	}
	reopened, _, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.AppendBlock(raw(`{"kind":"user","text":"after close"}`)); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(false); err != nil {
		t.Fatal(err)
	}
	log, err = settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if log.Clean {
		t.Fatal("a record after a close must clear clean")
	}
}

func TestJournalSetName(t *testing.T) {
	store := newStore(t)
	cwd := t.TempDir()
	journal, err := store.Create(cwd, nil, "First name")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AppendBlock(raw(`{"kind":"user","text":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if err := journal.SetName("Second name"); err != nil {
		t.Fatal(err)
	}
	if err := journal.SetName("  Final name  "); err != nil {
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
	if log.Header.Title != "Final name" {
		t.Fatalf("title = %q, want the last name", log.Header.Title)
	}
	infos, err := store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Title != "Final name" {
		t.Fatalf("infos = %+v, want the last name", infos)
	}
	appendLine(t, path, `{"type":"name","title":"torn`)
	log, err = settings.ReadSession(path)
	if err != nil {
		t.Fatal(err)
	}
	if log.Header.Title != "Final name" {
		t.Fatalf("title after a torn tail = %q", log.Header.Title)
	}
	infos, err = store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Title != "Final name" {
		t.Fatalf("infos after a torn tail = %+v", infos)
	}
	appendLine(t, path, `{"type":"block","block":{"kind":"notice","name":"oops"}}`)
	infos, err = store.List(cwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 || infos[0].Title != "Final name" {
		t.Fatalf("infos after an unrelated name field = %+v", infos)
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

func TestOverlayOnlyIncludesVisitedFlags(t *testing.T) {
	fs, _ := startupFlags()
	if err := fs.Parse([]string{"--agy", "/opt/agy", "--add-dir", "/one", "--add-dir", "/two"}); err != nil {
		t.Fatal(err)
	}
	overlay := settings.Overlay(fs, settings.StartupMapping())
	if len(overlay) != 2 {
		t.Fatalf("overlay = %v, want only the visited flags", overlay)
	}
	if overlay["agy.path"] != "/opt/agy" {
		t.Fatalf("agy.path = %q, want /opt/agy", overlay["agy.path"])
	}
	if overlay["add_dirs"] != "/one,/two" {
		t.Fatalf("add_dirs = %q, want the joined values", overlay["add_dirs"])
	}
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
		if key == llm.WebBraveKeyEnv {
			return "env-brave"
		}
		return "env-" + key
	}
	env := settings.EnvFunc(store, base)
	if got := env(llm.WebBraveKeyEnv); got != "env-brave" {
		t.Fatalf("brave = %q, want the environment fallback", got)
	}
	if got := env("OTHER"); got != "env-OTHER" {
		t.Fatalf("OTHER = %q, want the environment fallback", got)
	}
	if err := store.SetSecret(settings.SecretBrave, "  db-brave\n"); err != nil {
		t.Fatal(err)
	}
	if got := env(llm.WebBraveKeyEnv); got != "db-brave" {
		t.Fatalf("brave = %q, want the trimmed secret", got)
	}
	if got := settings.EnvFunc(nil, base)(llm.WebBraveKeyEnv); got != "env-brave" {
		t.Fatalf("nil store brave = %q, want the environment fallback", got)
	}
}

func TestSkillRootsFallBackToTheDefaults(t *testing.T) {
	dir := t.TempDir()
	skillsDir := filepath.Join(dir, "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := open(t, dir)
	roots := store.SkillRoots()
	if len(roots) == 0 || roots[0] != skillsDir {
		t.Fatalf("roots = %v, want %s first", roots, skillsDir)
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

func TestCatalogSkipsUnconfiguredProviders(t *testing.T) {
	s := newCatalogService(t, "", "")
	models, err := s.Catalog(t.Context())
	if err != nil {
		t.Fatalf("Catalog: %v", err)
	}
	if len(models) != 0 {
		t.Fatalf("models = %v", models)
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
	if err := s.Logout("zai"); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if ok, _ := s.Store.SecretStatus(settings.ProviderSecretName("zai")); ok {
		t.Fatal("Logout kept the secret")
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

func TestProvidersReportKindAndLocalCommandStatus(t *testing.T) {
	s := newService(t)
	found := map[string]bool{"agy": true}
	s.LookPath = func(command string) (string, error) {
		if found[command] {
			return "/usr/local/bin/" + command, nil
		}
		return "", os.ErrNotExist
	}
	statuses, err := s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	for _, name := range []string{"zai", "openai"} {
		status := statusOf(t, statuses, name)
		if status.Kind != "api" {
			t.Fatalf("%s kind = %q, want api", name, status.Kind)
		}
		if status.Command != "" || len(status.Args) != 0 || len(status.Models) != 0 {
			t.Fatalf("%s carries local transport fields: %+v", name, status)
		}
	}
	agy := statusOf(t, statuses, "antigravity")
	if agy.Kind != "antigravity" || agy.Command != "agy" {
		t.Fatalf("antigravity status = %+v", agy)
	}
	if agy.Source != "binary" || !agy.Configured {
		t.Fatalf("antigravity source = %q configured = %v", agy.Source, agy.Configured)
	}
	if agy.EnvVar != "" {
		t.Fatalf("antigravity env var = %q, want empty", agy.EnvVar)
	}

	delete(found, "agy")
	statuses, err = s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	agy = statusOf(t, statuses, "antigravity")
	if agy.Configured || agy.Source != "" || agy.Command != "agy" {
		t.Fatalf("missing agy status = %+v", agy)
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

func TestProvidersIncludeConfiguredProviders(t *testing.T) {
	s := newService(t)
	doc := `{"providers":{"proxy":{"baseURL":"https://proxy.test/v1","apiKeyEnv":"PROXY_KEY"}}}`
	if err := s.Store.SetModelConfig([]byte(doc)); err != nil {
		t.Fatalf("set model config: %v", err)
	}
	s.Getenv = func(name string) string {
		if name == "PROXY_KEY" {
			return "value"
		}
		return ""
	}
	statuses, err := s.Providers()
	if err != nil {
		t.Fatalf("Providers: %v", err)
	}
	status := statusOf(t, statuses, "proxy")
	if status.Source != "env" || status.EnvVar != "PROXY_KEY" {
		t.Fatalf("proxy status = %+v", status)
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

func TestSetChainPreservesOtherKeys(t *testing.T) {
	s := newService(t)
	base := `{"maxTokens":{"zai/a":1000},"preferences":["old/x"],"router":{"mode":"x"},"decider":{"mode":"x"},"roles":{"reviewer":["zai/r"]}}`
	if err := s.Store.SetModelConfig([]byte(base)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	if err := s.SetChain("primary", []string{"zai/a", "zai/b"}); err != nil {
		t.Fatalf("SetChain: %v", err)
	}
	top := topOf(t, s)
	if _, ok := top["maxTokens"]; !ok {
		t.Fatal("SetChain dropped maxTokens")
	}
	for _, key := range []string{"preferences", "router", "decider"} {
		if _, ok := top[key]; ok {
			t.Fatalf("SetChain kept %s", key)
		}
	}
	cfg, err := s.Store.ModelConfig()
	if err != nil {
		t.Fatalf("model config: %v", err)
	}
	if got := cfg.Chain(spec.Primary); len(got) != 2 || got[0] != "zai/a" || got[1] != "zai/b" {
		t.Fatalf("primary chain = %v", got)
	}
	if got := cfg.Chain(spec.Reviewer); len(got) != 1 || got[0] != "zai/r" {
		t.Fatalf("reviewer chain = %v", got)
	}
}

func TestSetChainStripsLegacyStagePool(t *testing.T) {
	s := newService(t)
	base := `{"stages":{"research":["zai/old"]},"roles":{"primary":["zai/a"]}}`
	if err := s.Store.SetModelConfig([]byte(base)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	if len(slots) != len(spec.AllRoles) {
		t.Fatalf("slots = %d, want %d", len(slots), len(spec.AllRoles))
	}
	if err := s.SetChain("reviewer", []string{"zai/r"}); err != nil {
		t.Fatalf("SetChain: %v", err)
	}
	if top := topOf(t, s); top["stages"] != nil {
		t.Fatalf("SetChain kept stages: %s", top["stages"])
	}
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

func TestChainsOrderAndDefaults(t *testing.T) {
	s := newService(t)
	slots, err := s.Chains()
	if err != nil {
		t.Fatalf("Chains: %v", err)
	}
	if len(slots) != len(spec.AllRoles) {
		t.Fatalf("slots = %d, want %d", len(slots), len(spec.AllRoles))
	}
	for i, want := range spec.AllRoles {
		if slots[i].Name != want.String() {
			t.Fatalf("slot %d = %+v, want role %s", i, slots[i], want)
		}
		if !slots[i].Default {
			t.Fatalf("%s is not marked as the default", want)
		}
		if len(slots[i].List) != 0 {
			t.Fatalf("%s list = %v, want empty", want, slots[i].List)
		}
	}
}

func TestResetAllChains(t *testing.T) {
	s := newService(t)
	if err := s.Store.SetModelConfig([]byte(`{"stages":{"plan":["zai/old"]},"roles":{"primary":["zai/a"]}}`)); err != nil {
		t.Fatalf("seed model config: %v", err)
	}
	if err := s.ResetAllChains(); err != nil {
		t.Fatalf("ResetAllChains: %v", err)
	}
	top := topOf(t, s)
	if _, ok := top["stages"]; ok {
		t.Fatal("ResetAllChains kept stages")
	}
	if _, ok := top["roles"]; ok {
		t.Fatal("ResetAllChains kept roles")
	}
}

func TestSetAndUnsetReportRestart(t *testing.T) {
	s := newService(t)
	restart, err := s.Set("log.level", "warn")
	if err != nil {
		t.Fatalf("Set log.level: %v", err)
	}
	if !restart {
		t.Fatal("log.level does not report a restart")
	}
	restart, err = s.Unset("log.level")
	if err != nil {
		t.Fatalf("Unset log.level: %v", err)
	}
	if !restart {
		t.Fatal("unset log.level does not report a restart")
	}
	if _, err := s.Set("bogus", "x"); err == nil {
		t.Fatal("Set accepted an unknown key")
	}
	if _, err := s.Unset("bogus"); err == nil {
		t.Fatal("Unset accepted an unknown key")
	}
}

func TestDeprecatedKeysAreNoOps(t *testing.T) {
	s := newService(t)
	for _, key := range []string{"default.model", "models.cycle"} {
		if !settings.Deprecated(key) {
			t.Fatalf("%q must be reported as deprecated", key)
		}
		if _, err := s.Set(key, "zai/a"); err != nil {
			t.Fatalf("Set(%q): %v", key, err)
		}
		entry, err := s.Store.Get(key)
		if err != nil {
			t.Fatalf("Get(%q): %v", key, err)
		}
		if entry.Source != settings.SourceDefault || entry.Value != "" {
			t.Fatalf("%q = %+v, want the empty default", key, entry)
		}
	}
	entries, err := s.Store.Entries()
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	for _, entry := range entries {
		if settings.Deprecated(entry.Key) {
			t.Fatalf("Entries listed the deprecated key %q", entry.Key)
		}
	}
}
