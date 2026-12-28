package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestChangedSettingsApplyToTheRunningDaemon(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	logger, level, err := newLevelLogger("info", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	agy := make(chan struct{}, 1)
	if err := store.Set("log.level", "debug"); err != nil {
		t.Fatal(err)
	}
	applySettings([]string{"log.level", "agy.auto_update"}, settingsTargets{store: store, logger: logger, level: level, agy: agy})
	if got := level.Level(); got != slog.LevelDebug {
		t.Fatalf("level = %v, want debug", got)
	}
	select {
	case <-agy:
	default:
		t.Fatal("a changed agy setting did not ask agy to be looked after")
	}
}

func TestTheWebUIMovesToANewAddressInPlace(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)
	ln, err := listenWeb("127.0.0.1:0", logger)
	if err != nil {
		t.Fatal(err)
	}
	ui := &webServer{handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }), ln: ln, log: logger}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- ui.run(ctx) }()
	before := ui.url()
	waitServes(t, before)
	if err := ui.Rebind("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	after := ui.url()
	if after == before {
		t.Fatalf("the address did not change: %s", after)
	}
	waitServes(t, after)
	deadline := time.Now().Add(30 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", before[len("http://"):], 100*time.Millisecond)
		if err != nil {
			break
		}
		_ = conn.Close()
		if time.Now().After(deadline) {
			t.Fatal("the old address still answers")
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run = %v", err)
	}
}

func waitServes(t *testing.T, url string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not answer: %v", url, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
