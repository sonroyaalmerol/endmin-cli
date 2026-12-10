package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/vfs"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
)

const workflowUsage = `workflow commands:
  endmin-cli workflow export [--all] [--knowledge] [--agent-dir <path>] <run-id> <dir>
  endmin-cli workflow ls [--agent-dir <path>] <vpath>
  endmin-cli workflow cat [--agent-dir <path>] <vpath>

The store lives in the agent directory (--agent-dir, ENDMIN_DIR or ~/.endmin-cli).
A vpath is an absolute path under <agent-dir>/workflows/endmin or a workspace-relative key.
export writes the stored run files byte-for-byte with their modes and refuses to overwrite.
Persisted files only are exported; --knowledge also writes the synthesized knowledge overlay.`

func runWorkflow(args []string) error {
	if len(args) == 0 {
		return errors.New(workflowUsage)
	}
	switch args[0] {
	case "export":
		return runWorkflowExport(args[1:])
	case "ls":
		return runWorkflowLs(args[1:])
	case "cat":
		return runWorkflowCat(args[1:])
	case "help", "-h", "--help":
		return errors.New(workflowUsage)
	}
	return fmt.Errorf("workflow: unknown subcommand %q\n%s", args[0], workflowUsage)
}

func resolveAgentDir(value string) (string, error) {
	dir := strings.TrimSpace(value)
	if dir == "" {
		def, err := core.DefaultAgentDir()
		if err != nil {
			return "", err
		}
		dir = def
	}
	return filepath.Abs(dir)
}

func openWorkflowStore(value string) (workflow.Store, error) {
	dir, err := resolveAgentDir(value)
	if err != nil {
		return workflow.Store{}, err
	}
	return workflow.Open(dir)
}

func runWorkflowExport(args []string) (err error) {
	flags := flag.NewFlagSet("workflow export", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	all := flags.Bool("all", false, "export every run")
	knowledge := flags.Bool("knowledge", false, "also export the synthesized knowledge overlay")
	agentDir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	rest := flags.Args()
	var runID, target string
	switch {
	case *all && len(rest) == 1:
		target = rest[0]
	case !*all && len(rest) == 2:
		runID, target = rest[0], rest[1]
	default:
		return errors.New("workflow export: usage: endmin-cli workflow export [--all] [--knowledge] [--agent-dir <path>] <run-id> <dir>")
	}
	store, err := openWorkflowStore(*agentDir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	return exportStore(store, runID, *all, *knowledge, target)
}

func exportStore(store workflow.Store, runID string, all, knowledge bool, target string) error {
	ids, err := exportRunIDs(store, runID, all)
	if err != nil {
		return err
	}
	type planned struct {
		entry  vfs.Entry
		target string
	}
	var plan []planned
	for _, id := range ids {
		entries, err := runEntries(store, id, knowledge)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			dest := filepath.Join(target, filepath.FromSlash(entry.Path))
			plan = append(plan, planned{entry: entry, target: dest})
		}
	}
	for _, item := range plan {
		_, err := os.Lstat(item.target)
		switch {
		case err == nil:
			return fmt.Errorf("workflow export: refusing to overwrite %s", item.target)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	for _, item := range plan {
		if err := writeExport(item.target, item.entry.Data, item.entry.Mode); err != nil {
			return err
		}
	}
	return nil
}

func exportRunIDs(store workflow.Store, runID string, all bool) ([]string, error) {
	if !all {
		id := strings.TrimPrefix(strings.TrimSpace(runID), "runs/")
		if id == "" || id == "." || strings.Contains(id, "/") {
			return nil, fmt.Errorf("workflow export: invalid run id %q", runID)
		}
		info, err := store.FS.Stat("runs/" + id)
		if err != nil {
			return nil, fmt.Errorf("workflow export: run %s: %w", id, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("workflow export: run %s is not a directory", id)
		}
		return []string{id}, nil
	}
	entries, err := store.FS.Stored("runs")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var ids []string
	for _, entry := range entries {
		rest, ok := strings.CutPrefix(entry.Path, "runs/")
		if !ok {
			continue
		}
		id, _, _ := strings.Cut(rest, "/")
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		return nil, errors.New("workflow export: no runs in the store")
	}
	return ids, nil
}

func runEntries(store workflow.Store, id string, knowledge bool) ([]vfs.Entry, error) {
	entries, err := store.FS.Stored("runs/" + id)
	if err != nil {
		return nil, err
	}
	if !knowledge {
		return entries, nil
	}
	synth, err := walkVirtual(store.FS, "runs/"+id+"/knowledge")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return entries, nil
		}
		return nil, err
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		seen[entry.Path] = true
	}
	for _, entry := range synth {
		if seen[entry.Path] {
			continue
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, nil
}

func walkVirtual(fsys *vfs.FS, root string) ([]vfs.Entry, error) {
	info, err := fsys.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		data, err := fsys.ReadFile(root)
		if err != nil {
			return nil, err
		}
		return []vfs.Entry{{Path: root, Data: data, Mode: info.Mode().Perm(), MTime: info.ModTime()}}, nil
	}
	var out []vfs.Entry
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := fsys.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			child := path.Join(dir, entry.Name())
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := walk(child); err != nil {
					return err
				}
				continue
			}
			data, err := fsys.ReadFile(child)
			if err != nil {
				return err
			}
			out = append(out, vfs.Entry{Path: child, Data: data, Mode: info.Mode().Perm(), MTime: info.ModTime()})
		}
		return nil
	}
	if err := walk(root); err != nil {
		return nil, err
	}
	return out, nil
}

func writeExport(target string, data []byte, mode fs.FileMode) (err error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o600
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, f.Close())
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Chmod(perm)
}

func runWorkflowLs(args []string) (err error) {
	flags := flag.NewFlagSet("workflow ls", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	agentDir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("workflow ls: usage: endmin-cli workflow ls [--agent-dir <path>] <vpath>")
	}
	store, err := openWorkflowStore(*agentDir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	text, err := listVirtual(store, flags.Arg(0))
	if err != nil {
		return err
	}
	_, err = io.WriteString(os.Stdout, text)
	return err
}

func listVirtual(store workflow.Store, raw string) (string, error) {
	key, err := virtualKey(store, raw)
	if err != nil {
		return "", err
	}
	info, err := store.FS.Stat(key)
	if err != nil {
		return "", fmt.Errorf("workflow ls: %s: %w", raw, err)
	}
	if !info.IsDir() {
		return key + "\n", nil
	}
	entries, err := store.FS.ReadDir(key)
	if err != nil {
		return "", fmt.Errorf("workflow ls: %s: %w", raw, err)
	}
	var lines []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		lines = append(lines, name)
	}
	if len(lines) == 0 {
		return "", nil
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func runWorkflowCat(args []string) (err error) {
	flags := flag.NewFlagSet("workflow cat", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	agentDir := flags.String("agent-dir", "", "agent state directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("workflow cat: usage: endmin-cli workflow cat [--agent-dir <path>] <vpath>")
	}
	store, err := openWorkflowStore(*agentDir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	data, err := catVirtual(store, flags.Arg(0))
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(data)
	return err
}

func catVirtual(store workflow.Store, raw string) ([]byte, error) {
	key, err := virtualKey(store, raw)
	if err != nil {
		return nil, err
	}
	if key == "." {
		return nil, fmt.Errorf("workflow cat: %s is a directory", raw)
	}
	data, err := store.FS.ReadFile(key)
	if err != nil {
		return nil, fmt.Errorf("workflow cat: %s: %w", raw, err)
	}
	return data, nil
}

func virtualKey(store workflow.Store, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("workflow: a virtual path is required")
	}
	if filepath.IsAbs(trimmed) {
		rel, ok := store.FS.Rel(trimmed)
		if !ok {
			return "", fmt.Errorf("workflow: %s is outside %s", trimmed, store.Workspace())
		}
		return rel, nil
	}
	cleaned := path.Clean(filepath.ToSlash(trimmed))
	if !fs.ValidPath(cleaned) {
		return "", fmt.Errorf("workflow: invalid virtual path %q", raw)
	}
	return cleaned, nil
}
