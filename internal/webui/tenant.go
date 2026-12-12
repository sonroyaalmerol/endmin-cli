package webui

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/netguard"
	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

type Tenant struct {
	Root            string
	Username        string
	Admin           bool
	AntigravityOff  bool
	AntigravityHome string
	Egress          *netguard.Policy
}

var errTenantOutsideRoot = errors.New("the path is outside your home directory")

func tenantRootDir(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", errors.New("webui: the tenant root is required")
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return filepath.Clean(root), nil
}

func resolveExistingPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	current := abs
	var missing []string
	for {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", err
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func withinRoot(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func (s *Server) tenantPath(raw string) string {
	value := strings.TrimSpace(raw)
	switch {
	case value == "" || value == "~" || value == "~/":
		return s.tenantRoot
	case strings.HasPrefix(value, "~/"):
		value = filepath.Join(s.tenantRoot, strings.TrimPrefix(value, "~/"))
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(s.tenantRoot, value)
	}
	resolved, err := resolveExistingPath(value)
	if err != nil || !withinRoot(s.tenantRoot, resolved) {
		return s.tenantRoot
	}
	return resolved
}

func (s *Server) tenantDir(raw string) (string, error) {
	if s.opts.Tenant == nil {
		return "", errTenantOutsideRoot
	}
	value := strings.TrimSpace(raw)
	switch {
	case value == "" || value == "~" || value == "~/":
		return s.tenantRoot, nil
	case strings.HasPrefix(value, "~/"):
		value = filepath.Join(s.tenantRoot, strings.TrimPrefix(value, "~/"))
	}
	if !filepath.IsAbs(value) {
		value = filepath.Join(s.tenantRoot, value)
	}
	resolved, err := resolveExistingPath(value)
	if err != nil {
		return "", err
	}
	if !withinRoot(s.tenantRoot, resolved) {
		return "", errTenantOutsideRoot
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("the path is not a folder")
	}
	return resolved, nil
}

func (s *Server) tenantLabel(path string) string {
	if s.opts.Tenant == nil || strings.TrimSpace(path) == "" {
		return path
	}
	rel, err := filepath.Rel(s.tenantRoot, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "~"
	}
	if rel == "." {
		return "~"
	}
	return "~/" + filepath.ToSlash(rel)
}

func (s *Server) antigravityHome() string {
	if s.opts.Tenant == nil || s.opts.Tenant.AntigravityOff {
		return ""
	}
	return strings.TrimSpace(s.opts.Tenant.AntigravityHome)
}

func antigravityTokenPath(home string) string {
	return filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
}

func tenantPathLabel(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." {
		return "~"
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "~"
	}
	return "~/" + filepath.ToSlash(rel)
}

func tenantCrumbs(root, path string) []views.DirEntry {
	crumbs := []views.DirEntry{{Name: "~", Path: tenantPathLabel(root, root)}}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return crumbs
	}
	current := root
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		crumbs = append(crumbs, views.DirEntry{Name: part, Path: tenantPathLabel(root, current)})
	}
	return crumbs
}
