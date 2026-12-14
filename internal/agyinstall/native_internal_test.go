package agyinstall

import (
	"strings"
	"testing"
	"time"
)

func TestParseDownloadBaseURLSchemeGate(t *testing.T) {
	script := []byte("#!/bin/sh\nexport DOWNLOAD_BASE_URL=\"http://mirror.example.test/cli\"\n")
	if got := parseDownloadBaseURL(script, false); got != "" {
		t.Fatalf("base = %q, want the cleartext mirror refused on an https host", got)
	}
	if got, want := parseDownloadBaseURL(script, true), "http://mirror.example.test/cli"; got != want {
		t.Fatalf("base = %q, want %q", got, want)
	}

	secure := []byte("DOWNLOAD_BASE_URL=https://mirror.example.test/cli/\n")
	if got, want := parseDownloadBaseURL(secure, false), "https://mirror.example.test/cli"; got != want {
		t.Fatalf("base = %q, want %q with the trailing slash trimmed", got, want)
	}

	for _, body := range []string{
		"#!/bin/sh\n",
		"DOWNLOAD_BASE_URL=ftp://mirror.example.test/cli\n",
		"DOWNLOAD_BASE_URL=/relative/path\n",
		"DOWNLOAD_BASE_URL=\"\"\n",
	} {
		if got := parseDownloadBaseURL([]byte(body), true); got != "" {
			t.Fatalf("base(%q) = %q, want no base", body, got)
		}
	}
}

func TestBackoffDelayNeverOverflows(t *testing.T) {
	cases := []struct {
		name     string
		base     time.Duration
		cap      time.Duration
		failures int
		want     time.Duration
	}{
		{name: "first failure", base: DefaultRetryInterval, cap: 24 * time.Hour, failures: 1, want: DefaultRetryInterval},
		{name: "doubles", base: DefaultRetryInterval, cap: 24 * time.Hour, failures: 3, want: time.Hour},
		{name: "capped by the interval", base: DefaultRetryInterval, cap: 24 * time.Hour, failures: 20, want: 24 * time.Hour},
		{name: "zero base uses the default", base: 0, cap: 24 * time.Hour, failures: 1, want: DefaultRetryInterval},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := backoffDelay(tc.base, tc.cap, tc.failures); got != tc.want {
				t.Fatalf("backoffDelay(%v, %v, %d) = %v, want %v", tc.base, tc.cap, tc.failures, got, tc.want)
			}
		})
	}

	// A hostile state file must never produce a negative or wrapped delay, with
	// or without an interval to cap it.
	for _, cap := range []time.Duration{0, time.Hour} {
		got := backoffDelay(DefaultRetryInterval, cap, 10_000)
		if got <= 0 {
			t.Fatalf("backoffDelay(cap=%v) = %v, want a positive delay", cap, got)
		}
		if cap > 0 && got != cap {
			t.Fatalf("backoffDelay(cap=%v) = %v, want the cap", cap, got)
		}
	}
}

func TestValidateScriptRejectsHostileBodies(t *testing.T) {
	cases := []struct {
		name        string
		scriptURL   string
		contentType string
		body        string
		want        string
	}{
		{name: "empty", scriptURL: "https://x.test/install.sh", body: "   \n"},
		{name: "nul", scriptURL: "https://x.test/install.sh", body: "#!/bin/sh\x00"},
		{name: "html type", scriptURL: "https://x.test/install.sh", contentType: "text/html; charset=utf-8", body: "#!/bin/sh\n"},
		{name: "xhtml type", scriptURL: "https://x.test/install.sh", contentType: "application/xhtml+xml", body: "#!/bin/sh\n"},
		{name: "json type", scriptURL: "https://x.test/install.sh", contentType: "application/json", body: "#!/bin/sh\n"},
		{name: "xml type", scriptURL: "https://x.test/install.sh", contentType: "application/xml", body: "#!/bin/sh\n"},
		{name: "doctype", scriptURL: "https://x.test/install.sh", body: "<!DOCTYPE html>"},
		{name: "html", scriptURL: "https://x.test/install.sh", body: "<HTML><body>x</body></HTML>"},
		{name: "head", scriptURL: "https://x.test/install.sh", body: "  <head>"},
		{name: "body", scriptURL: "https://x.test/install.sh", body: "<body>"},
		{name: "xml decl", scriptURL: "https://x.test/install.sh", body: "<?XML version=\"1.0\"?>"},
		{name: "no shebang", scriptURL: "https://x.test/install.sh", body: "echo hi\n"},
		{name: "python shebang", scriptURL: "https://x.test/install.sh", body: "#!/usr/bin/python\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateScript(tc.scriptURL, tc.contentType, []byte(tc.body)); err == nil {
				t.Fatalf("validateScript(%q) = nil, want a rejection", tc.body)
			}
		})
	}

	if err := validateScript("https://x.test/install.sh", "text/plain", []byte("#!/bin/bash\necho hi\n")); err != nil {
		t.Fatalf("a valid bash script was rejected: %v", err)
	}
	if err := validateScript("https://x.test/install.ps1", "", []byte("Write-Output 'hi'\n")); err != nil {
		t.Fatalf("a valid ps1 script was rejected: %v", err)
	}
}

func TestPlatformKeyNames(t *testing.T) {
	cases := []struct {
		goos   string
		goarch string
		musl   bool
		want   string
		ok     bool
	}{
		{goos: "linux", goarch: "amd64", want: "linux_amd64", ok: true},
		{goos: "linux", goarch: "arm64", musl: true, want: "linux_arm64_musl", ok: true},
		{goos: "darwin", goarch: "arm64", want: "darwin_arm64", ok: true},
		{goos: "windows", goarch: "amd64", want: "windows_amd64", ok: true},
		{goos: "linux", goarch: "386"},
		{goos: "freebsd", goarch: "amd64"},
	}
	for _, tc := range cases {
		got, ok := platformKey(tc.goos, tc.goarch, tc.musl)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("platformKey(%q, %q, %v) = %q, %v, want %q, %v", tc.goos, tc.goarch, tc.musl, got, ok, tc.want, tc.ok)
		}
	}
}

func TestSafeArchiveName(t *testing.T) {
	for _, name := range []string{"antigravity", "release/antigravity", "agy.exe"} {
		if !safeArchiveName(strings.ReplaceAll(name, `\`, "/")) {
			t.Fatalf("safeArchiveName(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"", "/etc/passwd", "../agy", "release/../../agy", `C:\agy.exe`} {
		if safeArchiveName(strings.ReplaceAll(name, `\`, "/")) {
			t.Fatalf("safeArchiveName(%q) = true, want false", name)
		}
	}
}
