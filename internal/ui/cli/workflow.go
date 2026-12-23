package cli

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
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp/external"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/driver"
	declspec "github.com/sonroyaalmerol/endmin-cli/internal/workflow/declarative/spec"
)

const workflowUsage = `workflow commands:
  endmin workflow export [--all] [--agent-dir <path>] <run-id> <dir>
  endmin workflow ls [--agent-dir <path>] <vpath>
  endmin workflow cat [--agent-dir <path>] <vpath>
  endmin workflow validate [--agent-dir <path>] <file>...

The store lives in the agent directory (--agent-dir, ENDMIN_DIR or ~/.endmin-cli).
A vpath is an absolute path under <agent-dir>/workflows/workflow or a workspace-relative key.
export writes the stored run files byte-for-byte with their modes and refuses to overwrite.`

func Workflow(args []string) error {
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
	case "validate":
		return runWorkflowValidate(args[1:])
	case "help", "-h", "--help":
		return errors.New(workflowUsage)
	}
	return fmt.Errorf("workflow: unknown subcommand %q\n%s", args[0], workflowUsage)
}

func openWorkflowStore(value string) (workflow.Store, error) {
	dir, err := AgentDir(value)
	if err != nil {
		return workflow.Store{}, err
	}
	// The store is shared by every workflow type; inspect it with the
	// contracts of the default one.
	wt, err := core.LookupType(core.DefaultType)
	if err != nil {
		return workflow.Store{}, err
	}
	return workflow.Open(dir, wt.Contracts)
}

func runWorkflowExport(args []string) (err error) {
	flags := flag.NewFlagSet("workflow export", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	all := flags.Bool("all", false, "export every run")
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
		return errors.New("workflow export: usage: endmin workflow export [--all] [--agent-dir <path>] <run-id> <dir>")
	}
	store, err := openWorkflowStore(*agentDir)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	return exportStore(store, runID, *all, target)
}

func exportStore(store workflow.Store, runID string, all bool, target string) error {
	ids, err := exportRunIDs(store, runID, all)
	if err != nil {
		return err
	}
	type planned struct {
		entry  workflow.VFSEntry
		target string
	}
	var plan []planned
	for _, id := range ids {
		entries, err := runEntries(store, id)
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

func runEntries(store workflow.Store, id string) ([]workflow.VFSEntry, error) {
	return store.FS.Stored("runs/" + id)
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
		return errors.New("workflow ls: usage: endmin workflow ls [--agent-dir <path>] <vpath>")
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
		return errors.New("workflow cat: usage: endmin workflow cat [--agent-dir <path>] <vpath>")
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

func runWorkflowValidate(args []string) error {
	flags, agentDir := Flags("workflow validate")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() == 0 {
		return errors.New("workflow validate: usage: endmin workflow validate [--agent-dir <path>] <file>...")
	}
	loadConfig := func() (external.Config, error) {
		dir, err := AgentDir(*agentDir)
		if err != nil {
			return external.Config{}, err
		}
		workspace, err := os.Getwd()
		if err != nil {
			return external.Config{}, err
		}
		return driver.LoadMCPConfig(dir, workspace)
	}
	var errs []error
	for _, path := range flags.Args() {
		m, err := declspec.LoadFile(path)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		if err := declspec.ValidateCanonicalNames(m); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		if err := declspec.ValidateMCPTools(m, loadConfig); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		steps, err := declspec.StepsNeedingApproval(m)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", path, err))
			continue
		}
		line := "valid: " + path
		if len(steps) > 0 {
			line += " (steps needing approval: " + strings.Join(steps, ", ") + ")"
		}
		if _, err := fmt.Fprintln(os.Stdout, line); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
