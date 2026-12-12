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
		{name: "the default is agy", want: driverAgy},
		{name: "the model config driver", doc: `{"driver":"acp"}`, want: driverACP},
		{name: "the db wins over the model config", doc: `{"driver":"acp"}`, value: "api", want: driverAPI},
		{name: "the flag wins over the db", value: "api", overlay: map[string]string{"driver": "acp"}, want: driverACP},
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
	option, err := driverOption(driverAgy, "", "/usr/local/bin/agy")
	if err != nil || option == nil {
		t.Fatalf("agy option = %v, %v", option, err)
	}
	option, err = driverOption(driverACP, "  other-agent --stdio --profile fast ", "")
	if err != nil || option == nil {
		t.Fatalf("acp option = %v, %v", option, err)
	}
	option, err = driverOption(driverACP, "other-agent", "/usr/local/bin/agy")
	if err != nil || option == nil {
		t.Fatalf("acp option without args = %v, %v", option, err)
	}
	option, err = driverOption(driverAPI, "", "")
	if err != nil || option == nil {
		t.Fatalf("api option = %v, %v", option, err)
	}
	cases := []struct {
		name    string
		driver  string
		command string
		want    string
	}{
		{"acp needs a command", driverACP, "   ", "driver acp: --driver-command is required"},
		{"unknown drivers are rejected", "bogus", "", `driver "bogus": unknown; use agy, acp or api`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := driverOption(tc.driver, tc.command, ""); err == nil || err.Error() != tc.want {
				t.Fatalf("driverOption(%q) err = %v, want %q", tc.driver, err, tc.want)
			}
		})
	}
}
