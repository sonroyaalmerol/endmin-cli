package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/acp"
	"github.com/sonroyaalmerol/endmin-cli/internal/pubsub"
)

func newBenchRuntime(tb testing.TB) (*Runtime, *Session) {
	tb.Helper()
	done := make(chan struct{})
	rt := &Runtime{
		bus:      pubsub.New[Event](256),
		done:     done,
		sessions: make(map[string]*Session),
	}
	rt.perms = newPermissionBroker(DefaultPermissionTimeout, done, rt.emit)
	rt.SetPolicy(PolicyFunc(func(context.Context, PermissionRequest) (Decision, error) {
		return Decision{Verdict: VerdictAllow}, nil
	}))
	session := &Session{rt: rt, id: "session-bench", cwd: tb.TempDir()}
	rt.sessions[session.id] = session
	return rt, session
}

func benchFileContent(size int) []byte {
	if size <= 0 {
		return nil
	}
	line := []byte("0123456789abcdef\n")
	return bytes.Repeat(line, size/len(line)+1)
}

func writeBenchFile(tb testing.TB, session *Session, size int) []byte {
	tb.Helper()
	content := benchFileContent(size)
	if err := os.WriteFile(filepath.Join(session.Cwd(), "large.txt"), content, 0o644); err != nil {
		tb.Fatal(err)
	}
	return content
}

func BenchmarkReadTextFile(b *testing.B) {
	rt, session := newBenchRuntime(b)
	writeBenchFile(b, session, 1<<20)
	line, limit := 2, 1024
	cases := []struct {
		name string
		req  acp.ReadTextFileParams
	}{
		{name: "full", req: acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt"}},
		{name: "lines", req: acp.ReadTextFileParams{SessionID: session.ID(), Path: "large.txt", Line: &line, Limit: &limit}},
	}
	ctx := context.Background()
	for _, testCase := range cases {
		b.Run(testCase.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := rt.readTextFile(ctx, testCase.req); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkWriteTextFile(b *testing.B) {
	rt, session := newBenchRuntime(b)
	req := acp.WriteTextFileParams{SessionID: session.ID(), Path: "large.txt", Content: strings.Repeat("x", 1<<20)}
	ctx := context.Background()
	b.ReportAllocs()
	b.SetBytes(int64(len(req.Content)))
	for b.Loop() {
		if err := rt.writeTextFile(ctx, req); err != nil {
			b.Fatal(err)
		}
	}
}
