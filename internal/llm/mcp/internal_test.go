package mcp

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

// brokenPipe takes that many bytes and fails.
type brokenPipe int

func (n brokenPipe) Write([]byte) (int, error) { return int(n), io.ErrClosedPipe }

func TestOnlyUnsentLinesCanBeRetried(t *testing.T) {
	for _, n := range []int{0, 1} {
		s := newStream(nil, brokenPipe(n))
		err := s.writeLine(context.Background(), []byte("request"))
		if !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, ErrUnsent) != (n == 0) {
			t.Fatalf("wrote %d bytes: %v", n, err)
		}
		if err := s.writeLine(context.Background(), []byte("next")); !errors.Is(err, ErrUnsent) {
			t.Fatalf("closed stream: %v", err)
		}
	}
}

func TestACallOnALostConnectionIsUnsent(t *testing.T) {
	reader, _ := io.Pipe()
	_, writer := io.Pipe()
	conn := NewConn(reader, writer, ServerInfo{})
	must.OK(t, conn.Close())
	if err := conn.Initialize(context.Background()); !errors.Is(err, ErrUnsent) {
		t.Fatalf("err = %v, want ErrUnsent", err)
	}
	if conn.Alive() {
		t.Fatal("a closed connection is not alive")
	}
}
