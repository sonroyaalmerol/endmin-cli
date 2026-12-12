package webui

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/webui/views"
)

const maxDirEntries = 2000

func (s *Server) handleDirs(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	browser := s.dirBrowser(query.Get("path"), query.Get("target"), query.Get("hidden") == "1")
	s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
}

func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "Invalid form")
		return
	}
	target := r.FormValue("target")
	hidden := r.FormValue("hidden") == "1"
	base := s.resolveDir(r.FormValue("path"))
	name := strings.TrimSpace(r.FormValue("name"))
	if err := validDirName(name); err != nil {
		browser := s.dirBrowser(base, target, hidden)
		browser.Error = err.Error()
		browser.NewName = name
		s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
		return
	}
	created := filepath.Join(base, name)
	perm := fs.FileMode(0o755)
	if s.opts.Tenant != nil {
		perm = 0o700
	}
	if err := os.Mkdir(created, perm); err != nil {
		browser := s.dirBrowser(base, target, hidden)
		browser.Error = "Could not create folder: " + mkdirMessage(err)
		browser.NewName = name
		s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
		return
	}
	browser := s.dirBrowser(created, target, hidden)
	browser.Notice = "Created " + s.tenantLabel(created)
	s.render(w, r, http.StatusOK, views.DirBrowserBody(browser))
}

func validDirName(name string) error {
	switch {
	case name == "":
		return errors.New("Folder name is required")
	case name == "." || name == "..":
		return errors.New("Folder name cannot be . or ..")
	case strings.ContainsAny(name, `/\`+"\x00"):
		return errors.New("Folder name cannot contain slashes")
	case len(name) > 255:
		return errors.New("Folder name is too long")
	}
	return nil
}

func mkdirMessage(err error) string {
	switch {
	case errors.Is(err, fs.ErrExist):
		return "it already exists"
	case errors.Is(err, fs.ErrPermission):
		return "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		return "the parent folder does not exist"
	}
	return err.Error()
}

func (s *Server) resolveDir(raw string) string {
	if s.opts.Tenant != nil {
		return s.tenantPath(raw)
	}
	value := strings.TrimSpace(raw)
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		home = ""
	}
	if value == "~" || strings.HasPrefix(value, "~/") {
		if home != "" {
			value = filepath.Join(home, strings.TrimPrefix(value, "~"))
		}
	}
	if value == "" {
		value = s.opts.DefaultCwd
	}
	if value == "" {
		value = home
	}
	if value == "" {
		value = string(filepath.Separator)
	}
	if !filepath.IsAbs(value) {
		if abs, err := filepath.Abs(value); err == nil {
			value = abs
		}
	}
	return filepath.Clean(value)
}

func (s *Server) dirBrowser(raw, target string, hidden bool) views.DirBrowser {
	path := s.resolveDir(raw)
	home, homeErr := os.UserHomeDir()
	if homeErr != nil {
		home = ""
	}
	display := path
	browser := views.DirBrowser{
		Path:   path,
		Target: views.DirTarget(target),
		Hidden: hidden,
		Home:   home,
		Crumbs: dirCrumbs(path),
	}
	if s.opts.Tenant != nil {
		display = s.tenantLabel(path)
		browser.Path = display
		browser.Home = s.tenantLabel(s.tenantRoot)
		browser.Crumbs = tenantCrumbs(s.tenantRoot, path)
	}
	if parent := filepath.Dir(path); parent != path {
		if s.opts.Tenant == nil || path != s.tenantRoot {
			browser.Parent = parent
			if s.opts.Tenant != nil {
				browser.Parent = s.tenantLabel(parent)
			}
		}
	}
	info, err := os.Stat(path)
	switch {
	case err != nil:
		browser.Error = dirErrorMessage(display, err)
		return browser
	case !info.IsDir():
		browser.Error = display + " is not a folder"
		return browser
	}
	browser.Exists = true
	entries, err := os.ReadDir(path)
	if err != nil {
		browser.Error = dirErrorMessage(display, err)
		return browser
	}
	for _, entry := range entries {
		name := entry.Name()
		isHidden := strings.HasPrefix(name, ".")
		if isHidden && !hidden {
			browser.HiddenCount++
			continue
		}
		child := filepath.Join(path, name)
		isDir := entry.IsDir()
		link := entry.Type()&fs.ModeSymlink != 0
		if link {
			if target, statErr := os.Stat(child); statErr == nil && target.IsDir() {
				isDir = true
			}
		}
		if !isDir {
			browser.FileCount++
			continue
		}
		if len(browser.Entries) >= maxDirEntries {
			browser.Truncated = true
			continue
		}
		entryPath := child
		if s.opts.Tenant != nil {
			entryPath = s.tenantLabel(child)
		}
		browser.Entries = append(browser.Entries, views.DirEntry{Name: name, Path: entryPath, Hidden: isHidden, Link: link})
	}
	sort.SliceStable(browser.Entries, func(i, j int) bool {
		return strings.ToLower(browser.Entries[i].Name) < strings.ToLower(browser.Entries[j].Name)
	})
	return browser
}

func dirErrorMessage(path string, err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return path + " does not exist"
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied: " + path
	}
	return err.Error()
}

func dirCrumbs(path string) []views.DirEntry {
	volume := filepath.VolumeName(path)
	rest := strings.TrimPrefix(path, volume)
	root := volume + string(filepath.Separator)
	crumbs := []views.DirEntry{{Name: root, Path: root}}
	current := root
	for part := range strings.SplitSeq(rest, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		crumbs = append(crumbs, views.DirEntry{Name: part, Path: current})
	}
	return crumbs
}
