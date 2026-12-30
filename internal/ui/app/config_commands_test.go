package app

import (
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"

	"github.com/sonroyaalmerol/endmin-cli/internal/ui/app/overlay"
)

func TestSettingItemTagsAndDoc(t *testing.T) {
	cfg := newFakeConfig().seedDefault("fs.advertise").seedFlag("web.addr", "0.0.0.0:1", "flag")
	entries, err := cfg.Settings()
	must.OK(t, err)
	seen := map[string]overlay.DialogItem{}
	for _, entry := range entries {
		seen[entry.Key] = settingItem(entry)
	}
	if got := seen["fs.advertise"]; got.Tag != "" || got.Value != "off" || !strings.Contains(got.Doc, "Default: off. Key: fs.advertise") {
		t.Fatalf("item = %#v", got)
	}
	if got := seen["web.addr"]; got.Tag != "set by flag" || got.Value != "0.0.0.0:1" {
		t.Fatalf("item = %#v", got)
	}
}
