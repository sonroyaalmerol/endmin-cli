package settings

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	// DefaultManifestBaseURL publishes the per-platform release manifests the
	// Go-native installer reads. It is only used when the official installer
	// script cannot run on this host or the release is newer than the script.
	AgyManifestBaseURL = "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app"
	// maxManifestBytes bounds one release manifest.
	maxManifestBytes = 64 << 10
	// maxBinaryBytes bounds the agy release payload and the extracted binary.
	maxBinaryBytes = 256 << 20
	// scriptTypePeekBytes bounds how much of a downloaded script is inspected for
	// an HTML or XML error page.
	scriptTypePeekBytes = 512
)

// htmlMediaTypes are the content types a captive portal or an error page answers
// with. A script served with one of them is never run.
var htmlMediaTypes = map[string]bool{
	"text/html":             true,
	"application/xhtml+xml": true,
	"application/json":      true,
	"application/xml":       true,
	"text/xml":              true,
}

// htmlPrefixes are the body prefixes a proxy or a login page starts with.
var htmlPrefixes = []string{"<!doctype", "<html", "<head", "<body", "<?xml"}

// manifest is the per-platform release description the updater service
// publishes: the version, the payload URL and its hex sha512.
type manifest struct {
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA512  string `json:"sha512"`
}

// validateScript rejects a download that is not the installer script: an empty
// body, a binary payload, an HTML or XML error page, or a shell script without a
// shebang. Running such a body through bash is how a captive portal turns into a
// confusing installer failure.
func validateScript(scriptURL, contentType string, data []byte) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("agyinstall: %s returned an empty script", scriptURL)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("agyinstall: %s returned a binary payload instead of a script", scriptURL)
	}
	if mediaType := contentTypeMediaType(contentType); htmlMediaTypes[mediaType] {
		return fmt.Errorf("agyinstall: %s answered with %q instead of a script", scriptURL, mediaType)
	}
	prefix := strings.ToLower(strings.TrimSpace(string(peek(data, scriptTypePeekBytes))))
	for _, bad := range htmlPrefixes {
		if strings.HasPrefix(prefix, bad) {
			return fmt.Errorf("agyinstall: %s answered with a %q document instead of a script", scriptURL, bad)
		}
	}
	if strings.HasSuffix(scriptURL, ".sh") && !hasShellShebang(data) {
		return fmt.Errorf("agyinstall: %s does not start with a shell shebang", scriptURL)
	}
	return nil
}

// contentTypeMediaType drops the parameters of a Content-Type header.
func contentTypeMediaType(contentType string) string {
	if idx := strings.IndexByte(contentType, ';'); idx >= 0 {
		contentType = contentType[:idx]
	}
	return strings.ToLower(strings.TrimSpace(contentType))
}

// peek returns at most n leading bytes of data.
func peek(data []byte, n int) []byte {
	if len(data) > n {
		return data[:n]
	}
	return data
}

// hasShellShebang reports whether the first line of a script is a shebang that
// names a POSIX shell. The official install.sh starts with `#!/bin/sh`.
func hasShellShebang(data []byte) bool {
	first, _, _ := strings.Cut(string(data), "\n")
	first = strings.ToLower(strings.TrimSpace(first))
	if !strings.HasPrefix(first, "#!") {
		return false
	}
	return strings.Contains(first, "sh") || strings.Contains(first, "env")
}

// defaultIsMusl reports whether the host links musl instead of glibc by looking
// for the musl dynamic loader every musl system installs.
func defaultIsMusl() bool {
	matches, err := filepath.Glob("/lib/ld-musl-*.so.1")
	if err != nil {
		return false
	}
	return len(matches) > 0
}

// platformKey maps the host to the manifest name the updater publishes. The musl
// suffix selects the statically linked Linux build.
func platformKey(goos, goarch string, musl bool) (string, bool) {
	switch goos {
	case goosLinux, goosDarwin, goosWindows:
	default:
		return "", false
	}
	switch goarch {
	case "amd64", "arm64":
	default:
		return "", false
	}
	key := goos + "_" + goarch
	if goos == goosLinux && musl {
		key += "_musl"
	}
	return key, true
}

// parseDownloadBaseURL extracts the base URL the official installer script
// publishes, so the Go-native installer reads the same release the script would
// have installed. An https base always qualifies; a plain http base is accepted
// only when allowHTTP is set, which the caller derives from the URL the script
// itself was downloaded from. A script served over https can therefore never
// downgrade the manifest to a cleartext mirror.
func parseDownloadBaseURL(script []byte, allowHTTP bool) string {
	for _, line := range strings.Split(string(script), "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "export ")
		if !strings.HasPrefix(line, "DOWNLOAD_BASE_URL=") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, "DOWNLOAD_BASE_URL="))
		if idx := strings.IndexAny(value, " \t#"); idx >= 0 {
			value = value[:idx]
		}
		value = strings.Trim(value, `"'`)
		parsed, err := url.Parse(value)
		if err != nil || parsed.Host == "" {
			return ""
		}
		switch parsed.Scheme {
		case "https":
		case "http":
			if !allowHTTP {
				return ""
			}
		default:
			return ""
		}
		return strings.TrimRight(parsed.String(), "/")
	}
	return ""
}

// musl reports whether the host links musl, tolerating an unset hook.
func (m *AgyInstallManager) musl() bool {
	if m.IsMusl == nil {
		return false
	}
	return m.IsMusl()
}

// installNative installs agy without a shell: it reads the release manifest for
// the host platform, streams the payload, verifies its sha512 and moves the
// binary into place. scriptData is the installer script that was already
// downloaded, when there was one, so its DOWNLOAD_BASE_URL still wins over the
// built-in default.
func (m *AgyInstallManager) installNative(ctx context.Context, agentDir string, scriptData []byte, logger *slog.Logger) (AgyInstallResult, error) {
	key, ok := platformKey(m.GOOS, m.GOARCH, m.musl())
	if !ok {
		logger.Warn("the Go-native agy installer does not support this platform", "goos", m.GOOS, "goarch", m.GOARCH)
		return AgyInstallResult{Skipped: true}, nil
	}
	dest := m.nativeDestination(logger)
	if dest == "" {
		logger.Warn("the Go-native agy installer has no destination for this platform", "goos", m.GOOS)
		return AgyInstallResult{}, errNoBinary
	}
	base := m.manifestBaseURL(scriptData, logger)
	spec, err := m.fetchManifest(ctx, base, key)
	if err != nil {
		logger.Warn("cannot read the agy release manifest", "base_url", base, "platform", key, "error", err)
		return AgyInstallResult{}, err
	}
	dir, err := os.MkdirTemp("", "endmin-agy-install-*")
	if err != nil {
		logger.Warn("cannot create a temporary directory for the agy download", "error", err)
		return AgyInstallResult{}, err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			logger.Warn("cannot remove the temporary agy download", "dir", dir, "error", err)
		}
	}()
	payload, err := m.fetchPayload(ctx, spec.URL, dir, spec.SHA512)
	if err != nil {
		logger.Warn("cannot download the agy release", "url", spec.URL, "version", spec.Version, "error", err)
		return AgyInstallResult{}, err
	}
	binary, err := payloadBinary(payload, spec.URL, dir)
	if err != nil {
		logger.Warn("cannot unpack the agy release", "url", spec.URL, "error", err)
		return AgyInstallResult{}, err
	}
	if err := m.installBinary(ctx, binary, dest); err != nil {
		logger.Warn("cannot install the downloaded agy binary", "dest", dest, "error", err)
		return AgyInstallResult{}, err
	}
	m.postInstallNative(ctx, dest, logger)
	path := m.resolve(logger)
	if path == "" {
		logger.Warn("the Go-native agy installer finished but no agy binary was found", "dest", dest)
		return AgyInstallResult{}, errNoBinary
	}
	if agentDir != "" {
		m.recordInstall(agentDir, logger)
	}
	logger.Info("agy installed from the release manifest", "path", path, "version", spec.Version, "agent_dir", agentDir)
	return AgyInstallResult{AgyPath: path, Installed: true}, nil
}

// nativeDestination is the first path the official installer writes to.
func (m *AgyInstallManager) nativeDestination(logger *slog.Logger) string {
	paths := m.defaultPaths(logger)
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

// manifestBaseURL resolves where the release manifests are read from: an explicit
// override, then the base URL the installer script published, then the default.
func (m *AgyInstallManager) manifestBaseURL(scriptData []byte, logger *slog.Logger) string {
	if base := strings.TrimSpace(m.ManifestBaseURL); base != "" && base != AgyManifestBaseURL {
		return strings.TrimRight(base, "/")
	}
	if base := parseDownloadBaseURL(scriptData, m.allowPlainHTTP()); base != "" {
		logger.Debug("using the download base URL the installer script published", "base_url", base)
		return base
	}
	return AgyManifestBaseURL
}

// allowPlainHTTP reports whether this host reads its releases from a cleartext
// mirror. Only an explicitly configured http installer base URL does that, which
// keeps a mirrored setup working without ever downgrading the official https
// install to http because of the text of a script.
func (m *AgyInstallManager) allowPlainHTTP() bool {
	parsed, err := url.Parse(strings.TrimSpace(m.InstallBaseURL))
	if err != nil {
		return false
	}
	return parsed.Scheme == "http"
}

// fetchManifest reads and validates one platform manifest.
func (m *AgyInstallManager) fetchManifest(ctx context.Context, base, key string) (manifest, error) {
	manifestURL := base + "/manifests/" + key + ".json"
	reqCtx := ctx
	if m.InstallTimeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, m.InstallTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return manifest{}, err
	}
	resp, err := m.HTTPClient.Do(req)
	if err != nil {
		return manifest{}, err
	}
	data, readErr := readManifestBody(resp, manifestURL)
	if readErr != nil {
		return manifest{}, readErr
	}
	var spec manifest
	if err := json.Unmarshal(data, &spec); err != nil {
		return manifest{}, fmt.Errorf("agyinstall: decode %s: %w", manifestURL, err)
	}
	if err := validateManifestPayloadURL(base, spec.URL); err != nil {
		return manifest{}, err
	}
	if _, err := decodeSHA512(spec.SHA512); err != nil {
		return manifest{}, fmt.Errorf("agyinstall: %s: %w", manifestURL, err)
	}
	return spec, nil
}

// readManifestBody reads a manifest response, bounding it and joining the body
// close into the returned error.
func readManifestBody(resp *http.Response, manifestURL string) (body []byte, err error) {
	defer func() {
		err = errors.Join(err, resp.Body.Close())
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, drainErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxManifestBytes))
		return nil, errors.Join(fmt.Errorf("agyinstall: %s answered %s", manifestURL, resp.Status), drainErr)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxManifestBytes {
		return nil, fmt.Errorf("agyinstall: %s is larger than %d bytes", manifestURL, maxManifestBytes)
	}
	return data, nil
}

// validateManifestPayloadURL accepts an https payload, or http when the manifest
// itself was read over http (a local mirror), and requires an absolute URL.
func validateManifestPayloadURL(base, raw string) error {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return fmt.Errorf("agyinstall: invalid release url: %w", err)
	}
	if parsed.Host == "" {
		return fmt.Errorf("agyinstall: release url %q has no host", raw)
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		baseURL, baseErr := url.Parse(base)
		if baseErr == nil && baseURL.Scheme == "http" {
			return nil
		}
		return fmt.Errorf("agyinstall: release url %q must use https", raw)
	default:
		return fmt.Errorf("agyinstall: release url %q must use http or https", raw)
	}
}

// decodeSHA512 decodes a hex sha512 digest and requires the full length.
func decodeSHA512(raw string) ([]byte, error) {
	digest, err := hex.DecodeString(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("sha512 %q: %w", raw, err)
	}
	if len(digest) != sha512.Size {
		return nil, fmt.Errorf("sha512 %q is %d bytes, want %d", raw, len(digest), sha512.Size)
	}
	return digest, nil
}

// fetchPayload streams the release payload into dir while hashing it, so a
// truncated, oversized or tampered download never becomes a binary.
func (m *AgyInstallManager) fetchPayload(ctx context.Context, rawURL, dir, wantSHA string) (path string, err error) {
	reqCtx := ctx
	if m.InstallTimeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, m.InstallTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := m.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, resp.Body.Close())
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, drainErr := io.Copy(io.Discard, io.LimitReader(resp.Body, scriptCapBytes))
		return "", errors.Join(fmt.Errorf("agyinstall: %s answered %s", rawURL, resp.Status), drainErr)
	}
	file, err := os.CreateTemp(dir, "payload-*")
	if err != nil {
		return "", err
	}
	name := file.Name()
	digest := sha512.New()
	written, err := io.Copy(io.MultiWriter(file, digest), io.LimitReader(resp.Body, maxBinaryBytes+1))
	if err == nil && written > maxBinaryBytes {
		err = fmt.Errorf("agyinstall: %s is larger than %d bytes", rawURL, maxBinaryBytes)
	}
	if err == nil {
		err = file.Sync()
	}
	if joined := errors.Join(err, file.Close()); joined != nil {
		return "", errors.Join(joined, os.Remove(name))
	}
	want, err := decodeSHA512(wantSHA)
	if err != nil {
		return "", errors.Join(err, os.Remove(name))
	}
	if subtle.ConstantTimeCompare(digest.Sum(nil), want) != 1 {
		return "", errors.Join(fmt.Errorf("agyinstall: %s does not match the published sha512", rawURL), os.Remove(name))
	}
	return name, nil
}

// payloadBinary returns the agy binary inside the downloaded payload. A gzip
// payload is unpacked; anything else is used as it is.
func payloadBinary(payloadPath, payloadURL, dir string) (string, error) {
	gzipped, err := isGzip(payloadPath)
	if err != nil {
		return "", err
	}
	if !gzipped && !isArchiveURL(payloadURL) {
		return payloadPath, nil
	}
	if !gzipped {
		return "", fmt.Errorf("agyinstall: %s is not a gzip archive", payloadURL)
	}
	return extractBinary(payloadPath, dir)
}

// isArchiveURL reports whether the payload URL names a gzip tarball.
func isArchiveURL(rawURL string) bool {
	lower := strings.ToLower(rawURL)
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
}

// isGzip reports whether the file starts with the gzip magic.
func isGzip(name string) (bool, error) {
	file, err := os.Open(name)
	if err != nil {
		return false, err
	}
	var magic [2]byte
	_, readErr := io.ReadFull(file, magic[:])
	closeErr := file.Close()
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !errors.Is(readErr, io.EOF) {
		return false, errors.Join(readErr, closeErr)
	}
	if closeErr != nil {
		return false, closeErr
	}
	return magic[0] == 0x1f && magic[1] == 0x8b, nil
}

// binaryNames are the file names the agy release uses inside its tarball.
var binaryNames = map[string]bool{
	"antigravity":     true,
	"antigravity.exe": true,
	"agy":             true,
	"agy.exe":         true,
}

// extractBinary unpacks the agy binary from a gzip tarball. Every header is
// validated, including the ones that follow the binary: an entry that escapes
// the archive or an absolute link target makes the whole release hostile, so the
// archive is refused even when the binary itself came first. The binary entry
// itself is streamed into dir.
func extractBinary(payloadPath, dir string) (extracted string, err error) {
	file, err := os.Open(payloadPath)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, file.Close())
	}()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, gz.Close())
	}()
	archive := tar.NewReader(gz)
	for {
		header, nextErr := archive.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return "", nextErr
		}
		name := strings.ReplaceAll(header.Name, `\`, "/")
		if !safeArchiveName(name) {
			return "", fmt.Errorf("agyinstall: the agy archive entry %q escapes the archive", header.Name)
		}
		base := strings.ToLower(path.Base(name))
		switch header.Typeflag {
		case tar.TypeSymlink, tar.TypeLink:
			if binaryNames[base] || !safeArchiveName(strings.ReplaceAll(header.Linkname, `\`, "/")) {
				return "", fmt.Errorf("agyinstall: the agy archive contains the link %q", header.Name)
			}
			continue
		case tar.TypeReg:
		default:
			continue
		}
		if header.Size > maxBinaryBytes {
			return "", fmt.Errorf("agyinstall: the agy archive entry %q is larger than %d bytes", header.Name, maxBinaryBytes)
		}
		if !binaryNames[base] || extracted != "" {
			continue
		}
		extractedPath, writeErr := writeEntry(archive, dir, path.Base(name))
		if writeErr != nil {
			return "", writeErr
		}
		extracted = extractedPath
	}
	if extracted == "" {
		return "", fmt.Errorf("agyinstall: the agy archive contains no agy binary")
	}
	return extracted, nil
}

// safeArchiveName rejects absolute paths and any parent reference.
func safeArchiveName(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") {
		return false
	}
	if len(name) > 1 && name[1] == ':' {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// writeEntry copies one archive entry into dir.
func writeEntry(reader io.Reader, dir, name string) (string, error) {
	file, err := os.CreateTemp(dir, "extract-*")
	if err != nil {
		return "", err
	}
	target := file.Name()
	written, err := io.Copy(file, io.LimitReader(reader, maxBinaryBytes+1))
	if err == nil && written > maxBinaryBytes {
		err = fmt.Errorf("agyinstall: the agy archive entry %q is larger than %d bytes", name, maxBinaryBytes)
	}
	if joined := errors.Join(err, file.Close()); joined != nil {
		return "", errors.Join(joined, os.Remove(target))
	}
	return target, nil
}

// installBinary atomically installs src at dest, replacing an existing binary.
func (m *AgyInstallManager) installBinary(ctx context.Context, src, dest string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, in.Close())
	}()
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(dest)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	installed := false
	defer func() {
		if !installed {
			err = errors.Join(err, os.Remove(name))
		}
	}()
	written, copyErr := io.Copy(tmp, in)
	if copyErr == nil && written > maxBinaryBytes {
		copyErr = fmt.Errorf("agyinstall: the agy binary is larger than %d bytes", maxBinaryBytes)
	}
	if copyErr == nil && m.GOOS != goosWindows {
		copyErr = tmp.Chmod(0o755)
	}
	if copyErr == nil {
		copyErr = tmp.Sync()
	}
	if joined := errors.Join(copyErr, tmp.Close()); joined != nil {
		return joined
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := fileio.Replace(name, dest); err != nil {
		return err
	}
	installed = true
	return nil
}

// postInstallNative runs the best-effort steps the official installer also runs:
// clearing the macOS quarantine flag and letting agy finish its own install.
// Every failure is a debug log, never an error.
func (m *AgyInstallManager) postInstallNative(ctx context.Context, dest string, logger *slog.Logger) {
	if m.GOOS == goosDarwin {
		if xattr, err := m.LookPath("xattr"); err == nil && strings.TrimSpace(xattr) != "" {
			res, runErr := m.RunCommand(ctx, "", []string{strings.TrimSpace(xattr), "-d", "com.apple.quarantine", dest}, nil, m.UpdateTimeout, scriptCapBytes)
			switch {
			case runErr != nil:
				logger.Debug("cannot clear the agy quarantine attribute", "error", runErr)
			case res.Code != 0:
				logger.Debug("xattr could not clear the agy quarantine attribute", "exit_code", res.Code, "stderr", strings.TrimSpace(res.Stderr))
			}
		}
	}
	res, err := m.RunCommand(ctx, "", []string{dest, "install"}, nil, m.UpdateTimeout, scriptCapBytes)
	switch {
	case err != nil:
		logger.Debug("the agy post-install step could not run", "error", err)
	case res.Code != 0 || res.TimedOut || res.ContextErr != nil:
		logger.Debug("the agy post-install step failed", "exit_code", res.Code, "timed_out", res.TimedOut)
	}
}
