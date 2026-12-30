package settings_test

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestEveryWriteTellsThoseWhoListen(t *testing.T) {
	store, err := settings.Open(t.TempDir())
	must.OK(t, err)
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
	must.OK(t, err)
	must.OK(t, store.Set("default.effort", "high"))
	must.OK(t, (&settings.ConfigService{Store: overlay}).SetChain("home", []string{"zai/glm-5"}))
	if heard != 2 {
		t.Fatalf("heard %d writes, want 2: one of the store and one through its overlay", heard)
	}
	stop()
	must.OK(t, store.Unset("default.effort"))
	if heard != 2 {
		t.Fatalf("heard %d writes after stopping, want none more", heard)
	}
}
