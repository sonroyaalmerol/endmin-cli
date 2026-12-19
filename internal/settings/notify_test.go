package settings_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestEveryWriteTellsThoseWhoListen(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	heard := 0
	stop := store.OnChange(func() {
		heard++
		if value, err := store.String("default.effort"); err != nil || value != "high" {
			t.Fatalf("effort during notification = %q, err = %v", value, err)
		}
	})
	if err := store.Set("default.effort", "unknown-effort"); err == nil || heard != 0 {
		t.Fatalf("invalid write: err=%v notifications=%d", err, heard)
	}
	overlay, err := store.WithOverlay(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set("default.effort", "high"); err != nil {
		t.Fatal(err)
	}
	if err := (&settings.ConfigService{Store: overlay}).SetChain("primary", []string{"zai/glm-5"}); err != nil {
		t.Fatal(err)
	}
	if heard != 2 {
		t.Fatalf("heard %d writes, want 2: one of the store and one through its overlay", heard)
	}
	stop()
	if err := store.Unset("default.effort"); err != nil {
		t.Fatal(err)
	}
	if heard != 2 {
		t.Fatalf("heard %d writes after stopping, want none more", heard)
	}
}
