package settings

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSecret = "GOCSPX-abcdefghijklmnopqrstuvwxyzAB"

func writeFile(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatalf("write the file: %v", err)
	}
	return path
}

func TestDiscoverFindsClientIDAndSecret(t *testing.T) {
	path := writeFile(t, []byte("prefix "+AgyConsumerClientID+" then some bytes "+testSecret+" suffix"))
	source := NewAgySource("", "", path)
	creds, err := source.Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != AgyConsumerClientID {
		t.Fatalf("client id = %q", creds.ClientID)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testSecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverFollowsShellWrapper(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "lib", "agy")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(real, []byte("bin "+AgyConsumerClientID+" x "+testSecret), 0o700); err != nil {
		t.Fatalf("write the binary: %v", err)
	}
	wrapper := filepath.Join(dir, "agy")
	script := "#!/bin/sh\nexport AGY_CLI_DISABLE_AUTO_UPDATE=1\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatalf("write the wrapper: %v", err)
	}
	creds, err := NewAgySource("", "", wrapper).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testSecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

// TestDiscoverFollowsCmdShim covers the npm/yarn launcher form Windows users
// get: a `.cmd` shim that points at the real binary through `%~dp0` rather than
// a `#!` shebang.
func TestDiscoverFollowsCmdShim(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "lib", "agy.exe")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(real, []byte("bin "+AgyConsumerClientID+" x "+testSecret), 0o700); err != nil {
		t.Fatalf("write the binary: %v", err)
	}
	shim := filepath.Join(dir, "agy.cmd")
	script := "@echo off\r\n\"%~dp0lib\\agy.exe\" %*\r\n"
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatalf("write the shim: %v", err)
	}
	creds, err := NewAgySource("", "", shim).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testSecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

// TestDiscoverFollowsPowerShellShim covers `.ps1` launchers, which reach their
// payload through `$PSScriptRoot` and the `&` call operator.
func TestDiscoverFollowsPowerShellShim(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "lib", "agy.exe")
	if err := os.MkdirAll(filepath.Dir(real), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(real, []byte("bin "+AgyConsumerClientID+" x "+testSecret), 0o700); err != nil {
		t.Fatalf("write the binary: %v", err)
	}
	shim := filepath.Join(dir, "agy.ps1")
	script := "#!/usr/bin/env pwsh\r\n& \"$PSScriptRoot/lib/agy.exe\" @args\r\n"
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatalf("write the shim: %v", err)
	}
	creds, err := NewAgySource("", "", shim).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testSecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestWrapperTargetRejectsVariables(t *testing.T) {
	path := writeFile(t, []byte("#!/bin/sh\nexec \"$HOME/agy\" \"$@\"\n"))
	if got := wrapperTarget(path); got != "" {
		t.Fatalf("target = %q", got)
	}
}

func TestDiscoverFindsSecretAcrossChunkBoundary(t *testing.T) {
	prefix := make([]byte, scanChunk-10)
	for i := range prefix {
		prefix[i] = 'a'
	}
	data := append(prefix, []byte(testSecret+"tail")...)
	path := writeFile(t, data)
	creds, err := NewAgySource("", "", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 1 || creds.Secrets[0] != testSecret {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverCapsSecrets(t *testing.T) {
	var builder strings.Builder
	builder.WriteString(AgyConsumerClientID)
	for i := range 5 {
		builder.WriteString(strings.Repeat("x", 20))
		builder.WriteString("GOCSPX-" + strings.Repeat(string(rune('a'+i)), 28))
	}
	path := writeFile(t, []byte(builder.String()))
	creds, err := NewAgySource("", "", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 3 {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverOrdersByDistance(t *testing.T) {
	far := "GOCSPX-" + strings.Repeat("f", 28)
	near := "GOCSPX-" + strings.Repeat("n", 28)
	content := strings.Repeat("x", 600) + far + strings.Repeat("x", 600) + AgyConsumerClientID + near
	path := writeFile(t, []byte(content))
	creds, err := NewAgySource("", "", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if len(creds.Secrets) != 2 || creds.Secrets[0] != near || creds.Secrets[1] != far {
		t.Fatalf("secrets = %v", creds.Secrets)
	}
}

func TestDiscoverUnavailable(t *testing.T) {
	path := writeFile(t, []byte("no credentials here"))
	_, err := NewAgySource("", "", path).Credentials()
	if !errors.Is(err, ErrAgyUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if _, err := NewAgySource("", "", filepath.Join(t.TempDir(), "missing")).Credentials(); !errors.Is(err, ErrAgyUnavailable) {
		t.Fatalf("error = %v", err)
	}
	dir := t.TempDir()
	if _, err := NewAgySource("", "", dir).Credentials(); !errors.Is(err, ErrAgyUnavailable) {
		t.Fatalf("error = %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := NewAgySource("", "", "").Credentials(); !errors.Is(err, ErrAgyUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestNewSourceExplicitSecretSkipsScan(t *testing.T) {
	source := NewAgySource("client-id", "explicit-secret", filepath.Join(t.TempDir(), "missing"))
	creds, err := source.Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != "client-id" || len(creds.Secrets) != 1 || creds.Secrets[0] != "explicit-secret" {
		t.Fatalf("credentials = %+v", creds)
	}
}

func TestNewSourceDefaultClient(t *testing.T) {
	path := writeFile(t, []byte(testSecret))
	creds, err := NewAgySource("", "secret", path).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != AgyConsumerClientID {
		t.Fatalf("client id = %q", creds.ClientID)
	}
}

func TestNewStaticSource(t *testing.T) {
	want := AgyCredentials{ClientID: "client-id", Secrets: []string{"secret"}}
	creds, err := NewAgyStaticSource(want).Credentials()
	if err != nil {
		t.Fatalf("credentials: %v", err)
	}
	if creds.ClientID != want.ClientID || len(creds.Secrets) != 1 || creds.Secrets[0] != want.Secrets[0] {
		t.Fatalf("credentials = %+v", creds)
	}
	if _, err := (*AgySource)(nil).Credentials(); !errors.Is(err, ErrAgyUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestRankSecrets(t *testing.T) {
	candidates := []secretCandidate{
		{value: "far", offset: 9000},
		{value: "near", offset: 1100},
		{value: "known", offset: 8000, known: true},
	}
	ids := []int64{1000}
	got := rankSecrets(candidates, ids, true, 3)
	if len(got) != 3 || got[0] != "known" || got[1] != "near" || got[2] != "far" {
		t.Fatalf("known-first order = %v", got)
	}
	got = rankSecrets(candidates, ids, false, 2)
	if len(got) != 2 || got[0] != "near" || got[1] != "known" {
		t.Fatalf("distance order = %v", got)
	}
	got = rankSecrets(candidates, nil, false, 3)
	if len(got) != 3 || got[0] != "near" || got[1] != "known" || got[2] != "far" {
		t.Fatalf("offset order = %v", got)
	}
}

func TestDistance(t *testing.T) {
	if got := distance(50, nil); got != 50 {
		t.Fatalf("distance = %d", got)
	}
	if got := distance(50, []int64{10, 80}); got != 30 {
		t.Fatalf("distance = %d", got)
	}
}

func TestSHA256Hex(t *testing.T) {
	if got := sha256Hex("abc"); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("hash = %q", got)
	}
	if isKnownSecret("GOCSPX-abcdefghijklmnopqrstuvwxyzAB") {
		t.Fatal("an arbitrary secret is marked as known")
	}
}
