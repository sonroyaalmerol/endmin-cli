package main

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func newStore(t *testing.T) *settings.Store {
	t.Helper()
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open settings: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close settings: %v", err)
		}
	})
	return store
}

func TestResolveDriver(t *testing.T) {
	cases := []struct {
		name    string
		doc     string
		value   string
		overlay map[string]string
		want    string
	}{
		{name: "default", want: driverAgy},
		{name: "model config", doc: `{"driver":"acp"}`, want: driverACP},
		{name: "db wins over the model config", doc: `{"driver":"acp"}`, value: "api", want: driverAPI},
		{name: "flag wins over the db", value: "api", overlay: map[string]string{"driver": "acp"}, want: driverACP},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			if tc.doc != "" {
				if err := store.SetModelConfig([]byte(tc.doc)); err != nil {
					t.Fatalf("set the model config: %v", err)
				}
			}
			if tc.value != "" {
				if err := store.Set("driver", tc.value); err != nil {
					t.Fatalf("set the driver: %v", err)
				}
			}
			effective := store
			if tc.overlay != nil {
				var err error
				effective, err = store.WithOverlay(tc.overlay)
				if err != nil {
					t.Fatalf("overlay: %v", err)
				}
			}
			got, err := resolveDriver(effective)
			if err != nil {
				t.Fatalf("resolveDriver: %v", err)
			}
			if got != tc.want {
				t.Fatalf("resolveDriver() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDriverOption(t *testing.T) {
	cases := []struct {
		name    string
		driver  string
		command string
		wantErr bool
	}{
		{name: "agy", driver: driverAgy},
		{name: "acp", driver: driverACP, command: "node server.js"},
		{name: "api", driver: driverAPI},
		{name: "acp missing command", driver: driverACP, wantErr: true},
		{name: "unknown", driver: "bogus", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			option, err := driverOption(tc.driver, tc.command, "/usr/local/bin/agy")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if option == nil {
				t.Fatal("expected option")
			}
		})
	}
}

func TestRunBridgeRequiresSocket(t *testing.T) {
	err := run([]string{"mcp-bridge"})
	if err == nil || err.Error() != "mcp-bridge: --socket is required" {
		t.Fatalf("run(mcp-bridge) error = %v", err)
	}
}
