package agent_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/agent"
)

func TestRuntimeVersionWarningFollowsExpectVersion(t *testing.T) {
	cases := []struct {
		name          string
		expectVersion string
		want          bool
	}{
		{"unset skips the check", "", false},
		{"a mismatched expectation warns", "9.9.9", true},
		{"a matching expectation stays quiet", "1", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
			rt, _ := newRuntime(t, func(opts *agent.Options) {
				opts.Logger = logger
				opts.ExpectVersion = tc.expectVersion
			})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := rt.Close(ctx); err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(buf.String(), "unverified")
			if got != tc.want {
				t.Fatalf("unverified warning = %t, want %t: %s", got, tc.want, buf.String())
			}
		})
	}
}
