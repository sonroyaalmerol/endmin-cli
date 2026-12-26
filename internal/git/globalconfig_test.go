package git_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/git"
)

func emptyHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	return home
}

func writeConfig(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readConfig(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func setName(t *testing.T, name string) {
	t.Helper()
	if err := git.SetGlobalConfig("user", "name", name); err != nil {
		t.Fatal(err)
	}
}

func TestGitConfigGlobalReplacesTheHomeFiles(t *testing.T) {
	home := emptyHome(t)
	writeConfig(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = Home\n")
	named := filepath.Join(t.TempDir(), "deep", "named")
	t.Setenv("GIT_CONFIG_GLOBAL", named)

	if got := git.GlobalConfig("user", "name"); got != "" {
		t.Errorf("name = %q, want none: GIT_CONFIG_GLOBAL hides ~/.gitconfig", got)
	}
	setName(t, "Ada")

	if got := git.GlobalConfig("user", "name"); got != "Ada" {
		t.Errorf("name = %q, want Ada from the file GIT_CONFIG_GLOBAL names", got)
	}
	if got := readConfig(t, filepath.Join(home, ".gitconfig")); !strings.Contains(got, "Home") {
		t.Errorf("~/.gitconfig = %q, want it untouched", got)
	}
}

func TestHomeGitConfigWinsOverXDGKeyByKey(t *testing.T) {
	home := emptyHome(t)
	writeConfig(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = Home\n")
	writeConfig(t, filepath.Join(home, ".config", "git", "config"), "[user]\n\tname = XDG\n\temail = xdg@example.com\n")

	if got := git.GlobalConfig("user", "name"); got != "Home" {
		t.Errorf("name = %q, want Home: ~/.gitconfig comes first", got)
	}
	if got := git.GlobalConfig("user", "email"); got != "xdg@example.com" {
		t.Errorf("email = %q, want the XDG one: ~/.gitconfig has none", got)
	}
}

func TestOnlyAnXDGGitConfigIsWrittenInPlace(t *testing.T) {
	home := emptyHome(t)
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	writeConfig(t, filepath.Join(xdg, "git", "config"), "[user]\n\tname = Old\n")

	setName(t, "Ada")

	if got := readConfig(t, filepath.Join(xdg, "git", "config")); !strings.Contains(got, "name = Ada") {
		t.Errorf("XDG config = %q, want the new name", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".gitconfig")); !os.IsNotExist(err) {
		t.Errorf("stat ~/.gitconfig = %v, want it not created beside an XDG config", err)
	}
}

func TestHomeGitConfigIsWrittenWhenBothExist(t *testing.T) {
	home := emptyHome(t)
	homeConfig := filepath.Join(home, ".gitconfig")
	xdgConfig := filepath.Join(home, ".config", "git", "config")
	writeConfig(t, homeConfig, "[user]\n\tname = Home\n")
	writeConfig(t, xdgConfig, "[user]\n\tname = XDG\n")

	setName(t, "Ada")

	if got := readConfig(t, homeConfig); !strings.Contains(got, "name = Ada") {
		t.Errorf("~/.gitconfig = %q, want the new name: it is read first", got)
	}
	if got := readConfig(t, xdgConfig); got != "[user]\n\tname = XDG\n" {
		t.Errorf("XDG config = %q, want it untouched beside ~/.gitconfig", got)
	}
}

func TestAMissingGitConfigIsCreatedInHome(t *testing.T) {
	home := emptyHome(t)

	setName(t, "  Ada # L  ")

	if got := readConfig(t, filepath.Join(home, ".gitconfig")); !strings.Contains(got, `name = "Ada # L"`) {
		t.Errorf("~/.gitconfig = %q, want the name trimmed and quoted so git keeps the #", got)
	}
	if got := git.GlobalConfig("user", "name"); got != "Ada # L" {
		t.Errorf("name = %q, want it read back past the #", got)
	}
}

func TestSettingGitConfigKeepsTheOtherSettings(t *testing.T) {
	home := emptyHome(t)
	path := filepath.Join(home, ".gitconfig")
	writeConfig(t, path, "[user]\n\temail = ada@example.com\n[alias]\n\tco = checkout\n[url \"git@github.com:\"]\n\tinsteadOf = https://github.com/\n")

	setName(t, "Ada")

	got := readConfig(t, path)
	for _, want := range []string{"email = ada@example.com", "co = checkout", `[url "git@github.com:"]`, "insteadOf = https://github.com/"} {
		if !strings.Contains(got, want) {
			t.Errorf("~/.gitconfig = %q, want %q kept", got, want)
		}
	}
}

func TestAnUnreadableGitConfigIsNotOverwritten(t *testing.T) {
	home := emptyHome(t)
	path := filepath.Join(home, ".gitconfig")
	writeConfig(t, path, "[user\n")

	if err := git.SetGlobalConfig("user", "name", "Ada"); err == nil {
		t.Error("error = nil, want the broken file reported")
	}
	if got := readConfig(t, path); got != "[user\n" {
		t.Errorf("~/.gitconfig = %q, want the broken file left as it was", got)
	}
}

func TestSettingGitConfigWritesThroughASymlink(t *testing.T) {
	home := emptyHome(t)
	target := filepath.Join(t.TempDir(), "dotfiles-gitconfig")
	writeConfig(t, target, "[user]\n\tname = Old\n")
	link := filepath.Join(home, ".gitconfig")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}

	setName(t, "Ada")

	if got := readConfig(t, target); !strings.Contains(got, "name = Ada") {
		t.Errorf("link target = %q, want the new name", got)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("lstat ~/.gitconfig = %v, %v, want it still a symlink", info, err)
	}
}
