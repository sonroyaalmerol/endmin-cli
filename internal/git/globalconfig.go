package git

import (
	"bytes"
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing/format/config"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fileio"
)

const (
	newConfigPerm    fs.FileMode = 0o644
	newConfigDirPerm fs.FileMode = 0o700
)

func GlobalConfig(section, key string) string {
	paths, err := globalConfigPaths()
	if err != nil {
		return ""
	}
	for _, path := range paths {
		cfg, err := decodeConfig(path)
		if err != nil {
			continue
		}
		if options := cfg.Section(section).Options; options.Has(key) {
			return strings.TrimSpace(options.Get(key))
		}
	}
	return ""
}

func SetGlobalConfig(section, key, value string) error {
	paths, err := globalConfigPaths()
	if err != nil {
		return err
	}
	path := paths[0]
	for _, candidate := range paths {
		if _, err := os.Stat(candidate); err == nil {
			path = candidate
			break
		}
	}
	perm := newConfigPerm
	target, err := filepath.EvalSymlinks(path)
	switch {
	case err == nil:
		info, err := os.Stat(target)
		if err != nil {
			return err
		}
		path, perm = target, info.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	cfg, err := decodeConfig(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	cfg.Section(section).SetOption(key, strings.TrimSpace(value))
	var encoded bytes.Buffer
	if err := config.NewEncoder(&encoded).Encode(cfg); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), newConfigDirPerm); err != nil {
		return err
	}
	return fileio.WriteAtomic(path, encoded.Bytes(), perm)
}

func globalConfigPaths() ([]string, error) {
	if path := os.Getenv("GIT_CONFIG_GLOBAL"); path != "" {
		return []string{path}, nil
	}
	home := os.Getenv("HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return nil, err
		}
	}
	xdg := cmp.Or(os.Getenv("XDG_CONFIG_HOME"), filepath.Join(home, ".config"))
	return []string{filepath.Join(home, ".gitconfig"), filepath.Join(xdg, "git", "config")}, nil
}

func decodeConfig(path string) (*config.Config, error) {
	cfg := config.New()
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	return cfg, config.NewDecoder(bytes.NewReader(data)).Decode(cfg)
}
