package settings_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
)

func TestEnvFuncPrefersTheBraveSecret(t *testing.T) {
	store := open(t, t.TempDir())
	base := func(key string) string {
		if key == llm.WebBraveKeyEnv {
			return "env-brave"
		}
		return "env-" + key
	}
	env := settings.EnvFunc(store, base)
	if got := env(llm.WebBraveKeyEnv); got != "env-brave" {
		t.Fatalf("brave = %q, want the environment fallback", got)
	}
	if got := env("OTHER"); got != "env-OTHER" {
		t.Fatalf("OTHER = %q, want the environment fallback", got)
	}
	if err := store.SetSecret(settings.SecretBrave, "  db-brave\n"); err != nil {
		t.Fatal(err)
	}
	if got := env(llm.WebBraveKeyEnv); got != "db-brave" {
		t.Fatalf("brave = %q, want the trimmed secret", got)
	}
	if got := settings.EnvFunc(nil, base)(llm.WebBraveKeyEnv); got != "env-brave" {
		t.Fatalf("nil store brave = %q, want the environment fallback", got)
	}
}

func TestSkillRootsFallBackToTheDefaults(t *testing.T) {
	dir := t.TempDir()
	skillsDir := filepath.Join(dir, "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := open(t, dir)
	roots := store.SkillRoots()
	if len(roots) == 0 || roots[0] != skillsDir {
		t.Fatalf("roots = %v, want %s first", roots, skillsDir)
	}
	extra := t.TempDir()
	if err := store.Set("skills.roots", extra); err != nil {
		t.Fatal(err)
	}
	if roots := store.SkillRoots(); len(roots) != 1 || roots[0] != extra {
		t.Fatalf("roots = %v, want [%s]", roots, extra)
	}
}

func TestSkillAllowlist(t *testing.T) {
	store := open(t, t.TempDir())
	if got := store.SkillAllowlist(); got != nil {
		t.Fatalf("allowlist = %v, want nil for every skill", got)
	}
	if err := store.Set("skills.enabled", "golang, react"); err != nil {
		t.Fatal(err)
	}
	got := store.SkillAllowlist()
	if len(got) != 2 || got[0] != "golang" || got[1] != "react" {
		t.Fatalf("allowlist = %v, want [golang react]", got)
	}
}
