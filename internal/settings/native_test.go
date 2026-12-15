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
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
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
