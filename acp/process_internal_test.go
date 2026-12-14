package acp

import (
	"strings"
	"testing"
)

func TestRingBufferKeepsTail(t *testing.T) {
	ring := newRingBuffer(8)
	_, _ = ring.Write([]byte("abcdef"))
	_, _ = ring.Write([]byte("ghij"))
	if ring.String() != "cdefghij" {
		t.Fatalf("ring = %q", ring.String())
	}
}

func TestArgvHonoursRawArgs(t *testing.T) {
	raw := Config{
		RawArgs: true,
		Args:    []string{"--stdio", "--profile", "fast"},
		AddDirs: []string{"/tmp/one"},
		Agent:   "endmin",
		LogFile: "/tmp/one.log",
	}
	if got := strings.Join(raw.argv(), " "); got != "--stdio --profile fast" {
		t.Fatalf("raw argv = %q, want the args verbatim", got)
	}
	flagged := Config{
		Args:    []string{"--stdio"},
		AddDirs: []string{"/tmp/one"},
		Agent:   "endmin",
	}
	if got := strings.Join(flagged.argv(), " "); got != "acp --add-dir /tmp/one --agent endmin --stdio" {
		t.Fatalf("argv = %q, want the agy flags then the args", got)
	}
}
