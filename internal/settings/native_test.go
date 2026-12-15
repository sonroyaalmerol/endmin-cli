package settings_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	// maxManifestBytesTest mirrors the manifest cap the installer enforces.
	maxManifestBytesTest = 64 << 10
	// maxBinaryBytesTest mirrors the release payload cap the installer enforces.
	maxBinaryBytesTest = 256 << 20
)

// manifestBody is the per-platform release manifest the updater service
// publishes.
type manifestBody struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

// serveRelease publishes the release manifest for key plus the payload it points
// at. tweak can rewrite the manifest, and script answers every other path first
// and reports whether it handled the request.
func (h *testHost) serveRelease(t *testing.T, key string, payload []byte, tweak func(*manifestBody), script func(http.ResponseWriter, *http.Request) bool) {
	t.Helper()
	digest := sha512.Sum512(payload)
	body := manifestBody{
		Version: "1.2.3",
		URL:     h.server.URL + "/release/payload.bin",
		SHA512:  hex.EncodeToString(digest[:]),
	}
	if tweak != nil {
		tweak(&body)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode manifest: %v", err)
	}
	h.setServe(func(w http.ResponseWriter, r *http.Request) {
		if script != nil && script(w, r) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/manifests/"+key+".json") {
			if _, writeErr := w.Write(encoded); writeErr != nil {
				t.Errorf("write manifest: %v", writeErr)
			}
			return
		}
		if _, writeErr := w.Write(payload); writeErr != nil {
			t.Errorf("write payload: %v", writeErr)
		}
	})
}

// tarEntry is one file the tarGz helper writes.
type tarEntry struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
}

// tarGz builds a gzip tarball from entries.
func tarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		typeflag := entry.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		header := &tar.Header{
			Name:     entry.name,
			Mode:     0o755,
			Size:     int64(len(entry.body)),
			Typeflag: typeflag,
			Linkname: entry.linkname,
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatalf("write header %q: %v", entry.name, err)
		}
		if _, err := tw.Write(entry.body); err != nil {
			t.Fatalf("write body %q: %v", entry.name, err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatalf("close archive: %v", err)
	}
	return buf.Bytes()
}

// oversizedTarGz builds a tarball whose single regular entry claims a size above
// the binary cap. The header alone drives the extractor to reject it, so the
// body is never written.
func oversizedTarGz(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	header := &tar.Header{
		Name:     "antigravity",
		Mode:     0o755,
		Size:     maxBinaryBytesTest + 1,
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatalf("write oversized header: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// nativeDest is where the manager installs agy for this fake host.
func nativeDest(h *testHost) string {
	return filepath.Join(h.home, ".local", "bin", "agy")
}

func readDest(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func TestInstallNativeFromARawBinary(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	payload := []byte("#!/bin/sh\necho agy\n")
	h.serveRelease(t, "linux_amd64", payload, nil, nil)

	res := h.ensure(h.config())
	dest := nativeDest(h)
	if !res.Installed || res.AgyPath != dest {
		t.Fatalf("result = %+v, want a native install at %s", res, dest)
	}
	if got := readDest(t, dest); !bytes.Equal(got, payload) {
		t.Fatalf("installed payload = %q, want %q", got, payload)
	}
	info, err := os.Stat(dest)
	if err != nil {
		t.Fatalf("stat %s: %v", dest, err)
	}
	if info.Mode().Perm()&0o111 == 0 && runtime.GOOS != "windows" {
		t.Fatalf("mode = %v, want an executable binary", info.Mode())
	}
	if paths := h.requestedPaths(); len(paths) != 2 || paths[0] != "/manifests/linux_amd64.json" {
		t.Fatalf("requested paths = %v, want the manifest then the payload", paths)
	}
	state := readStateFile(t, h.agent)
	if !state.LastAttemptAt.Equal(h.currentTime()) || !state.LastSuccessAt.Equal(h.currentTime()) {
		t.Fatalf("state = %+v, want both timestamps at %v", state, h.currentTime())
	}
	if !h.logsContain("missing_tools") {
		t.Fatalf("logs = %q, want a warning naming the missing tools", h.logs.String())
	}
}

func TestInstallNativeExtractsATarball(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	binary := []byte("agy-binary")
	payload := tarGz(t, tarEntry{name: "release/antigravity", body: binary})
	h.serveRelease(t, "linux_amd64", payload, func(body *manifestBody) {
		body.URL = h.server.URL + "/release/cli_linux_x64.tar.gz"
	}, nil)

	res := h.ensure(h.config())
	if !res.Installed {
		t.Fatalf("result = %+v, want a native install", res)
	}
	if got := readDest(t, nativeDest(h)); !bytes.Equal(got, binary) {
		t.Fatalf("installed payload = %q, want the tarball entry %q", got, binary)
	}
}

func TestInstallNativeSelectsTheMuslRelease(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	h.manager.IsMusl = func() bool { return true }
	h.serveRelease(t, "linux_amd64_musl", []byte("agy"), nil, nil)

	res := h.ensure(h.config())
	if !res.Installed {
		t.Fatalf("result = %+v, want a native install", res)
	}
	paths := h.requestedPaths()
	if len(paths) == 0 || paths[0] != "/manifests/linux_amd64_musl.json" {
		t.Fatalf("requested paths = %v, want the musl manifest first", paths)
	}
}

func TestInstallNativeUsesTheScriptDownloadBase(t *testing.T) {
	h := newHost(t, "linux")
	// Leave ManifestBaseURL unset so the URL the script publishes wins over the
	// built-in default.
	h.manager.ManifestBaseURL = ""
	payload := []byte("agy-from-mirror")
	h.serveRelease(t, "linux_amd64", payload, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/install.sh" {
			return false
		}
		script := "#!/bin/sh\nexport DOWNLOAD_BASE_URL=\"" + h.server.URL + "/mirror\"\n"
		if _, err := w.Write([]byte(script)); err != nil {
			t.Errorf("write script: %v", err)
		}
		return true
	})
	// The script cannot run on this host even though every tool resolves.
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{}, exec.ErrNotFound
	})

	res := h.ensure(h.config())
	if !res.Installed || res.AgyPath != nativeDest(h) {
		t.Fatalf("result = %+v, want the native install", res)
	}
	if got := readDest(t, nativeDest(h)); !bytes.Equal(got, payload) {
		t.Fatalf("installed payload = %q, want %q", got, payload)
	}
	if paths := h.requestedPaths(); !containsPath(paths, "/mirror/manifests/linux_amd64.json") {
		t.Fatalf("requested paths = %v, want the mirror manifest", paths)
	}
}

func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want {
			return true
		}
	}
	return false
}

func TestInstallNativeRejectsAMismatchedDigest(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	h.serveRelease(t, "linux_amd64", []byte("tampered"), func(body *manifestBody) {
		body.SHA512 = strings.Repeat("ab", 64)
	}, nil)

	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{}) {
		t.Fatalf("result = %+v, want a non-fatal failure", res)
	}
	if !h.logsContain("does not match the published sha512") {
		t.Fatalf("logs = %q, want the digest warning", h.logs.String())
	}
	if _, err := os.Stat(nativeDest(h)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a tampered payload must not be installed: %v", err)
	}
}

func TestInstallNativeRejectsArchiveEscapes(t *testing.T) {
	cases := []struct {
		name    string
		entries []tarEntry
		want    string
	}{
		{
			name: "path traversal",
			entries: []tarEntry{
				{name: "antigravity", body: []byte("ok")},
				{name: "../agy", body: []byte("escape")},
			},
			want: "escapes the archive",
		},
		{
			name: "symlink",
			entries: []tarEntry{
				{name: "antigravity", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
			},
			want: "contains the link",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t, "linux")
			h.dropScriptTools()
			payload := tarGz(t, tc.entries...)
			h.serveRelease(t, "linux_amd64", payload, func(body *manifestBody) {
				body.URL = h.server.URL + "/release/cli_linux_x64.tar.gz"
			}, nil)
			res := h.ensure(h.config())
			if res != (settings.AgyInstallResult{}) {
				t.Fatalf("result = %+v, want a non-fatal failure", res)
			}
			if !h.logsContain(tc.want) {
				t.Fatalf("logs = %q, want %q", h.logs.String(), tc.want)
			}
			if _, err := os.Stat(nativeDest(h)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a hostile archive must not be installed: %v", err)
			}
		})
	}
}

func TestInstallNativeRejectsAnOversizedManifest(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	h.setServe(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write(bytes.Repeat([]byte("a"), maxManifestBytesTest+1)); err != nil {
			t.Errorf("write manifest: %v", err)
		}
	})
	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{}) {
		t.Fatalf("result = %+v, want a non-fatal failure", res)
	}
	if !h.logsContain("is larger than") {
		t.Fatalf("logs = %q, want an oversize warning", h.logs.String())
	}
}

func TestInstallNativeRejectsAnOversizedBinary(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	payload := oversizedTarGz(t)
	h.serveRelease(t, "linux_amd64", payload, func(body *manifestBody) {
		body.URL = h.server.URL + "/release/cli_linux_x64.tar.gz"
	}, nil)
	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{}) {
		t.Fatalf("result = %+v, want a non-fatal failure", res)
	}
	if !h.logsContain("is larger than") && !h.logsContain("larger than") {
		t.Fatalf("logs = %q, want an oversize warning", h.logs.String())
	}
}

func TestInstallNativeRejectsAnInvalidManifestURL(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	h.serveRelease(t, "linux_amd64", []byte("agy"), func(body *manifestBody) {
		body.URL = "ftp://mirror.example.test/agy"
	}, nil)
	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{}) {
		t.Fatalf("result = %+v, want a non-fatal failure", res)
	}
	if !h.logsContain("cannot read the agy release manifest") {
		t.Fatalf("logs = %q, want a manifest warning", h.logs.String())
	}
	if h.requestCount() != 1 {
		t.Fatalf("requests = %d, want only the manifest", h.requestCount())
	}
}

func TestInstallNativeSkipsAnUnsupportedArch(t *testing.T) {
	h := newHost(t, "linux")
	h.dropScriptTools()
	h.manager.GOARCH = "386"
	res := h.ensure(h.config())
	if res != (settings.AgyInstallResult{Skipped: true}) {
		t.Fatalf("result = %+v, want a skipped install", res)
	}
	if h.requestCount() != 0 {
		t.Fatalf("requests = %d, want none for an unsupported arch", h.requestCount())
	}
	if !h.logsContain("does not support this platform") {
		t.Fatalf("logs = %q, want a platform warning", h.logs.String())
	}
}

func TestEnsureHonoursTheInstallBaseURLOverride(t *testing.T) {
	h := newHost(t, "linux")
	h.manager.InstallBaseURL = "https://unused.invalid/cli"
	agyPath := nativeDest(h)
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{}, ensureFile(agyPath, 0o755)
	})
	cfg := h.config()
	cfg.InstallBaseURL = " " + h.server.URL + "/ "
	res := h.ensure(cfg)
	if !res.Installed || res.AgyPath != agyPath {
		t.Fatalf("result = %+v, want an install from the override", res)
	}
	if paths := h.requestedPaths(); len(paths) != 1 || paths[0] != "/install.sh" {
		t.Fatalf("requested paths = %v, want [/install.sh]", paths)
	}
}

func TestInvalidInstallBaseURLIsAWarning(t *testing.T) {
	h := newHost(t, "linux")
	agyPath := nativeDest(h)
	h.setExecute(func(context.Context, runCall) (base.RunResult, error) {
		return base.RunResult{}, ensureFile(agyPath, 0o755)
	})
	cfg := h.config()
	cfg.InstallBaseURL = "ftp://mirror.invalid/cli"
	res := h.ensure(cfg)
	if !res.Installed || res.AgyPath != agyPath {
		t.Fatalf("result = %+v, want the built-in base URL to keep working", res)
	}
	if !h.logsContain("ignoring agy.install_base_url") {
		t.Fatalf("logs = %q, want the override warning", h.logs.String())
	}
	if paths := h.requestedPaths(); len(paths) != 1 || paths[0] != "/install.sh" {
		t.Fatalf("requested paths = %v, want [/install.sh] from the default base", paths)
	}
}

// TestInvalidScriptsFallBackToTheNativeInstall makes sure a captive portal, an
// error page or a truncated download never reaches bash: every rejected payload
// must fall back to the manifest installer.
func TestInvalidScriptsFallBackToTheNativeInstall(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "html content type", contentType: "text/html; charset=utf-8", body: shellScript},
		{name: "doctype prefix", body: "<!DOCTYPE html><html>login</html>"},
		{name: "xml prefix", body: "<?xml version=\"1.0\"?><error/>"},
		{name: "json content type", contentType: "application/json", body: shellScript},
		{name: "nul bytes", body: "#!/bin/sh\x00\x00"},
		{name: "empty body", body: ""},
		{name: "missing shebang", body: "echo install agy\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHost(t, "linux")
			payload := []byte("agy-from-manifest")
			h.serveRelease(t, "linux_amd64", payload, nil, func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path != "/install.sh" {
					return false
				}
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				if _, err := w.Write([]byte(tc.body)); err != nil {
					t.Errorf("write script: %v", err)
				}
				return true
			})
			res := h.ensure(h.config())
			if !res.Installed || res.AgyPath != nativeDest(h) {
				t.Fatalf("result = %+v, want the native fallback install", res)
			}
			if got := readDest(t, nativeDest(h)); !bytes.Equal(got, payload) {
				t.Fatalf("installed payload = %q, want %q", got, payload)
			}
			if !h.logsContain("falling back to the Go-native agy installer") {
				t.Fatalf("logs = %q, want the fallback warning", h.logs.String())
			}
			if calls := h.calls(); len(calls) != 1 {
				// Only the best-effort `agy install` post step may run; the script
				// must never be handed to bash.
				t.Fatalf("commands = %v, want only the post-install step", calls)
			}
		})
	}
}

type envMap map[string]string

func (e envMap) get(key string) string { return e[key] }

func writeLegacy(t *testing.T, dir, name, body string, perm os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

func legacyFixture(t *testing.T) (string, envMap) {
	t.Helper()
	dir := t.TempDir()
	doc := `{"providers":{"custom":{"baseURL":"https://custom.test/v1","apiKeyEnv":"CUSTOM_KEY"}}}`
	writeLegacy(t, dir, "workflow-models.json", doc, 0o600)
	writeLegacy(t, dir, "keys/openai", "sk-openai-key-value\n", 0o600)
	writeLegacy(t, dir, "keys/bad", "sk-bad", 0o644)
	env := envMap{
		"ENDMIN_SKILL_ROOTS":   "/srv/skills" + string(os.PathListSeparator) + "/opt/skills",
		"ENDMIN_SKILLS":        "deploy, release",
		"BRAVE_API_KEY":        "brave-key-value",
		"CUSTOM_KEY":           "custom-secret-value",
		"OPENAI_API_KEY":       "ignored-without-a-provider-entry",
		"OLLAMA_CLOUD_API_KEY": "ollama-cloud-secret-value",
	}
	return dir, env
}

func TestMigrateLegacyImports(t *testing.T) {
	dir, env := legacyFixture(t)
	beforeDoc := readFile(t, filepath.Join(dir, "workflow-models.json"))
	beforeKey := readFile(t, filepath.Join(dir, "keys/openai"))
	store := open(t, dir)

	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertList(t, store, "skills.roots", []string{"/srv/skills", "/opt/skills"})
	assertList(t, store, "skills.enabled", []string{"deploy", "release"})
	entry, err := store.Get("driver")
	if err != nil {
		t.Fatalf("Get(driver) err = %v, want deprecated keys to read cleanly", err)
	}
	if entry.Value != "" || entry.Source != settings.SourceDefault {
		t.Fatalf("driver = %+v, want a deprecated key left at its empty default", entry)
	}
	for _, gone := range []string{"driver", "driver.command"} {
		if contains(report.Imported, gone) {
			t.Fatalf("Report.Imported = %v, %q must not be imported", report.Imported, gone)
		}
	}

	assertSecret(t, store, "brave", "brave-key-value")
	assertSecret(t, store, "provider/openai", "sk-openai-key-value")
	assertSecret(t, store, "provider/custom", "custom-secret-value")
	assertSecret(t, store, "provider/ollama-cloud", "ollama-cloud-secret-value")
	if _, ok, _ := store.Secret("provider/ignored-without-a-provider-entry"); ok {
		t.Fatal("a provider absent from the model config and the builtins must not be imported")
	}

	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig err = %v", err)
	}
	if _, ok := cfg.Providers["custom"]; !ok {
		t.Fatalf("the legacy model config was not imported: %+v", cfg.Providers)
	}
	for _, want := range []string{"skills.roots", "docs/modelconfig", "secrets/brave", "secrets/provider/openai"} {
		if !contains(report.Imported, want) {
			t.Errorf("Report.Imported = %v, want %q", report.Imported, want)
		}
	}
	if runtime.GOOS != "windows" {
		if len(report.Skipped) != 1 || !strings.Contains(report.Skipped[0], "keys/bad") || !strings.Contains(report.Skipped[0], "0644") {
			t.Fatalf("Report.Skipped = %v", report.Skipped)
		}
	}

	if !bytes.Equal(beforeDoc, readFile(t, filepath.Join(dir, "workflow-models.json"))) {
		t.Fatal("the legacy model config file changed")
	}
	if !bytes.Equal(beforeKey, readFile(t, filepath.Join(dir, "keys/openai"))) {
		t.Fatal("the legacy key file changed")
	}
}

func TestMigrateLegacySecondRunIsNoop(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false); err != nil {
		t.Fatalf("first migrate err = %v", err)
	}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second migrate err = %v", err)
	}
	if len(report.Imported) != 0 || len(report.Skipped) != 0 {
		t.Fatalf("second run = %+v, want an empty report", report)
	}
	assertList(t, store, "skills.roots", []string{"/srv/skills", "/opt/skills"})
	assertSecret(t, store, "brave", "brave-key-value")
}

func TestMigrateLegacyBuiltinEnvDoesNotOverwrite(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if err := store.SetSecret("provider/ollama-cloud", "stored-secret"); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false); err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertSecret(t, store, "provider/ollama-cloud", "stored-secret")
}

func TestMigrateLegacyBuiltinEnvRunsOnceAfterV1(t *testing.T) {
	dir := t.TempDir()
	db, err := base.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *base.Tx) error {
		return tx.Put("meta", "migrated_v1", []byte("2026-01-01T00:00:00Z"))
	}); err != nil {
		t.Fatalf("mark v1: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	store := open(t, dir)
	env := envMap{"OLLAMA_CLOUD_API_KEY": "late-builtin-key", "CUSTOM_KEY": "custom-secret-value"}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertSecret(t, store, "provider/ollama-cloud", "late-builtin-key")
	if !contains(report.Imported, "secrets/provider/ollama-cloud") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
	if _, ok, _ := store.Secret("provider/custom"); ok {
		t.Fatal("the builtin pass imported a configured provider without reading the model config")
	}
	again, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second migrate err = %v", err)
	}
	if len(again.Imported) != 0 || len(again.Skipped) != 0 {
		t.Fatalf("second run = %+v, want an empty report", again)
	}
}

func TestMigrateLegacyForceOverwrites(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false); err != nil {
		t.Fatalf("first migrate err = %v", err)
	}
	second := envMap{}
	for key, value := range env {
		second[key] = value
	}
	second["ENDMIN_SKILLS"] = "deploy"
	second["BRAVE_API_KEY"] = "brave-key-value-2"
	if _, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: second.get}, false); err != nil {
		t.Fatalf("unforced migrate err = %v", err)
	}
	assertList(t, store, "skills.enabled", []string{"deploy", "release"})
	assertSecret(t, store, "brave", "brave-key-value")

	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: second.get}, true)
	if err != nil {
		t.Fatalf("forced migrate err = %v", err)
	}
	assertList(t, store, "skills.enabled", []string{"deploy"})
	assertSecret(t, store, "brave", "brave-key-value-2")
	if !contains(report.Imported, "skills.enabled") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
}

func TestMigrateLegacyKeepsExistingValues(t *testing.T) {
	dir, env := legacyFixture(t)
	store := open(t, dir)
	if err := store.Set("agy.path", "/usr/local/bin/agy"); err != nil {
		t.Fatalf("Set err = %v", err)
	}
	if err := store.SetSecret("provider/openai", "sk-db-value"); err != nil {
		t.Fatalf("SetSecret err = %v", err)
	}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	assertValue(t, store, "agy.path", "/usr/local/bin/agy")
	assertSecret(t, store, "provider/openai", "sk-db-value")
	if contains(report.Imported, "agy.path") || contains(report.Imported, "secrets/provider/openai") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
}

func TestMigrateLegacySkipsAnInvalidModelConfig(t *testing.T) {
	dir := t.TempDir()
	writeLegacy(t, dir, "workflow-models.json", `{"bogus":1}`, 0o600)
	store := open(t, dir)
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	if len(report.Skipped) != 1 || !strings.Contains(report.Skipped[0], "workflow-models.json") {
		t.Fatalf("Report.Skipped = %v", report.Skipped)
	}
	doc, err := store.ModelConfigDoc()
	if err != nil {
		t.Fatalf("ModelConfigDoc err = %v", err)
	}
	if len(doc) != 0 {
		t.Fatalf("an invalid doc was imported: %s", doc)
	}
	again, err := store.MigrateLegacy(t.Context(), settings.Legacy{AgentDir: dir, Env: envMap{}.get}, false)
	if err != nil {
		t.Fatalf("second migrate err = %v", err)
	}
	if len(again.Skipped) != 0 {
		t.Fatalf("the marker was not written: %v", again.Skipped)
	}
}

func TestMigrateLegacyWithoutAnAgentDir(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	env := envMap{"ENDMIN_SKILLS": "deploy, release"}
	report, err := store.MigrateLegacy(t.Context(), settings.Legacy{Env: env.get}, false)
	if err != nil {
		t.Fatalf("MigrateLegacy err = %v", err)
	}
	if !contains(report.Imported, "skills.enabled") {
		t.Fatalf("Report.Imported = %v", report.Imported)
	}
	assertList(t, store, "skills.enabled", []string{"deploy", "release"})
}

func TestMigrateLegacyHonoursACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	store := open(t, t.TempDir())
	if _, err := store.MigrateLegacy(ctx, settings.Legacy{}, false); err == nil {
		t.Fatal("MigrateLegacy must fail on a cancelled context")
	}
}

func assertValue(t *testing.T, store *settings.Store, key, want string) {
	t.Helper()
	entry, err := store.Get(key)
	if err != nil {
		t.Fatalf("Get(%q) err = %v", key, err)
	}
	if entry.Value != want {
		t.Fatalf("Get(%q) = %q, want %q", key, entry.Value, want)
	}
}

func assertList(t *testing.T, store *settings.Store, key string, want []string) {
	t.Helper()
	got, err := store.List(key)
	if err != nil {
		t.Fatalf("List(%q) err = %v", key, err)
	}
	if len(got) != len(want) {
		t.Fatalf("List(%q) = %v, want %v", key, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("List(%q) = %v, want %v", key, got, want)
		}
	}
}

func assertSecret(t *testing.T, store *settings.Store, name, want string) {
	t.Helper()
	got, ok, err := store.Secret(name)
	if err != nil {
		t.Fatalf("Secret(%q) err = %v", name, err)
	}
	if !ok || got != want {
		t.Fatalf("Secret(%q) = %q, %v, want %q", name, got, ok, want)
	}
}

func contains(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestMigrateLegacyDefaultModelPrependsPrimary(t *testing.T) {
	dir := t.TempDir()
	store := open(t, dir)
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["a/b"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	db, err := base.OpenDB(filepath.Join(dir, settings.DBName))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.Update(func(tx *base.Tx) error {
		return tx.Put("values", "default.model", []byte("foo/bar"))
	}); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	model, err := store.MigrateLegacyDefaultModel()
	if err != nil {
		t.Fatalf("MigrateLegacyDefaultModel: %v", err)
	}
	if model != "foo/bar" {
		t.Fatalf("migrated model = %q", model)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary = %v", got)
	}
	if got, err := store.String("default.model"); err != nil || got != "" {
		t.Fatalf("default.model = %q, %v", got, err)
	}
	second, err := store.MigrateLegacyDefaultModel()
	if err != nil {
		t.Fatalf("second MigrateLegacyDefaultModel: %v", err)
	}
	if second != "" {
		t.Fatalf("second migration returned %q", second)
	}
	after, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := after.Chain(spec.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary after the second migration = %v", got)
	}
}

func TestMigrateLegacyDefaultModelKeepsExistingEntry(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["foo/bar","a/b"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	if err := store.Set("default.model", "foo/bar"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if _, err := store.MigrateLegacyDefaultModel(); err != nil {
		t.Fatalf("MigrateLegacyDefaultModel: %v", err)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Primary); strings.Join(got, ",") != "foo/bar,a/b" {
		t.Fatalf("primary = %v", got)
	}
}

func TestMigrateLegacyDefaultModelWithoutAValueIsANoop(t *testing.T) {
	store := open(t, t.TempDir())
	if err := store.SetModelConfig([]byte(`{"roles":{"primary":["a/b"]}}`)); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}
	model, err := store.MigrateLegacyDefaultModel()
	if err != nil {
		t.Fatalf("MigrateLegacyDefaultModel: %v", err)
	}
	if model != "" {
		t.Fatalf("migrated model = %q", model)
	}
	cfg, err := store.ModelConfig()
	if err != nil {
		t.Fatalf("ModelConfig: %v", err)
	}
	if got := cfg.Chain(spec.Primary); strings.Join(got, ",") != "a/b" {
		t.Fatalf("primary = %v", got)
	}
}
