package settings_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestWatchReportsWhatAnotherProcessChanged(t *testing.T) {
	dir := t.TempDir()
	daemon := open(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	got := make(chan []string, 4)
	go settings.Watch(ctx, daemon, 10*time.Millisecond, slog.New(slog.DiscardHandler), func(keys []string) { got <- keys })
	time.Sleep(30 * time.Millisecond)
	if err := open(t, dir).Set("log.level", "debug"); err != nil {
		t.Fatal(err)
	}
	select {
	case keys := <-got:
		if !slices.Equal(keys, []string{"log.level"}) {
			t.Fatalf("changed = %v", keys)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the change was not reported")
	}
}
