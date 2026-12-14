package settings_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/role"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflowdb"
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
	db, err := workflowdb.Open(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *workflowdb.Tx) error {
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
	if len(cfg.Chain(role.Scout)) != 1 {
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
