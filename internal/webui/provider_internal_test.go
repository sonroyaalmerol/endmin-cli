package webui

import (
	"fmt"
	"testing"
	"time"
)

func TestMarkRefreshPrunesStaleTokens(t *testing.T) {
	p := &OIDCProvider{refreshes: make(map[string]time.Time)}
	now := time.Unix(1_000_000, 0)
	for i := range 100 {
		if !p.markRefresh(fmt.Sprintf("token-%d", i), now) {
			t.Fatalf("markRefresh rejected a fresh token %d", i)
		}
		now = now.Add(refreshCooldown)
	}
	if len(p.refreshes) != 1 {
		t.Fatalf("refreshes = %d, want 1", len(p.refreshes))
	}
	if _, ok := p.refreshes["token-99"]; !ok {
		t.Fatal("the newest refresh was pruned")
	}
	if p.markRefresh("token-99", now.Add(-time.Second)) {
		t.Fatal("markRefresh accepted a token inside the cooldown")
	}
}

func TestValidateKeepsIssuerTrailingSlash(t *testing.T) {
	cfg, err := OIDCConfig{Issuer: " https://idp.example/app/ ", ClientID: "id", RedirectURL: "https://rp.example/auth/callback"}.validate()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Issuer != "https://idp.example/app/" {
		t.Fatalf("issuer = %q", cfg.Issuer)
	}
}
