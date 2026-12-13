package common

import "testing"

func TestFormatTokens(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{0, "0"},
		{7, "7"},
		{999, "999"},
		{1000, "1k"},
		{1200, "1.2k"},
		{1234, "1.2k"},
		{9999, "10k"},
		{12000, "12k"},
		{123456, "123k"},
		{999999, "999k"},
		{1000000, "1M"},
		{1200000, "1.2M"},
		{12345678, "12.3M"},
	}
	for _, tc := range cases {
		if got := FormatTokens(tc.in); got != tc.want {
			t.Fatalf("FormatTokens(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestShortenHome(t *testing.T) {
	cases := []struct {
		path string
		home string
		want string
	}{
		{"/home/u", "/home/u", "~"},
		{"/home/u/code/x", "/home/u", "~/code/x"},
		{"/home/other/x", "/home/u", "/home/other/x"},
		{"relative/dir", "/home/u", "relative/dir"},
		{"/home/u", "", "/home/u"},
	}
	for _, tc := range cases {
		if got := ShortenHome(tc.path, tc.home); got != tc.want {
			t.Fatalf("ShortenHome(%q, %q) = %q, want %q", tc.path, tc.home, got, tc.want)
		}
	}
}

func TestProviderModelLabel(t *testing.T) {
	if got := ProviderModelLabel("deepseek/deepseek-chat", ""); got != "(deepseek) deepseek-chat" {
		t.Fatalf("label = %q", got)
	}
	if got := ProviderModelLabel("gemini-4-neon-medium", "agy"); got != "(antigravity) gemini-4-neon-medium" {
		t.Fatalf("label = %q", got)
	}
	if got := ProviderModelLabel("", ""); got != "no model" {
		t.Fatalf("label = %q", got)
	}
}
