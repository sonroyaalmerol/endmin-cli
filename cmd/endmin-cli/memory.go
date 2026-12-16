package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sonroyaalmerol/endmin-cli/internal/memory"
)

const memoryUsage = `memory commands:
  endmin-cli memory show [--agent-dir <path>] [--cwd <path>] [--scope user|repo]
  endmin-cli memory set-instructions [--scope user|repo] [--for workflow:<type>|role:<role>] [--agent-dir <path>] [--cwd <path>] <text|->
  endmin-cli memory set-rule [--scope user|repo] [--name <name>] [--glob <glob>]... [--delete] [--agent-dir <path>] [--cwd <path>] [<content|->]
  endmin-cli memory consolidate [--agent-dir <path>] [--cwd <path>]
  endmin-cli memory clear --scope user|repo [--agent-dir <path>] [--cwd <path>]

Persistent memory lives in <agent-dir>/memory.db (--agent-dir, ENDMIN_DIR or ~/.endmin-cli),
never inside the project: it is one file, so writing it stays sequential on an HDD.
--cwd picks the working directory the repository identity is resolved from (default: the
current directory), so a worktree and its main checkout share the same repo memory.
--scope user is machine-wide, repo (the default) covers one repository.
set-instructions and set-rule read the text from stdin when the argument is - or absent.
--for narrows instructions to the sessions of one workflow type, such as workflow:ops, or the
workers of one role, such as role:technician, which also covers technician-linux and the rest.
clear requires an explicit --scope: it never wipes both scopes at once.`

func runMemory(args []string, stdin io.Reader, stdout io.Writer) (err error) {
	if len(args) == 0 {
		return errors.New(memoryUsage)
	}
	switch args[0] {
	case "show":
		return runMemoryShow(args[1:], stdout)
	case "set-instructions":
		return runMemorySetInstructions(args[1:], stdin, stdout)
	case "set-rule":
		return runMemorySetRule(args[1:], stdin, stdout)
	case "consolidate":
		return runMemoryConsolidate(args[1:], stdout)
	case "clear":
		return runMemoryClear(args[1:], stdout)
	case "help", "-h", "--help":
		return errors.New(memoryUsage)
	}
	return fmt.Errorf("memory: unknown subcommand %q\n%s", args[0], memoryUsage)
}

// memoryFlagSet is the flag set every memory subcommand shares. The scope
// default differs per subcommand, so the caller sets it.
func memoryFlagSet(name, scopeDefault string) (*flag.FlagSet, *string, *string, *string) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	agentDir := flags.String("agent-dir", "", "agent state directory")
	cwd := flags.String("cwd", "", "working directory the repository identity resolves from")
	scope := flags.String("scope", scopeDefault, "memory scope: user or repo")
	return flags, agentDir, cwd, scope
}

// openMemory opens the store under the agent directory for the repository that
// cwd belongs to. It is the only place a subcommand touches the store, so every
// one of them writes to the same single file.
func openMemory(agentDir, cwd string) (*memory.Store, error) {
	dir, err := resolveAgentDir(agentDir)
	if err != nil {
		return nil, err
	}
	workDir := strings.TrimSpace(cwd)
	if workDir == "" {
		workDir, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	repo, err := memory.ResolveRepoID(workDir)
	if err != nil {
		return nil, err
	}
	return memory.Open(dir, repo)
}

// resolvedScope normalizes --scope. The repository identity is resolved
// separately, so the empty repo id is not an error here.
func resolvedScope(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case memory.ScopeUser:
		return memory.ScopeUser, nil
	case memory.ScopeRepo:
		return memory.ScopeRepo, nil
	}
	return "", fmt.Errorf("%w: %q, want user or repo", memory.ErrNoScope, raw)
}

// readText returns the argument, or stdin when the caller passed - or nothing at
// all: piping a long instruction set is the common operator case.
func readText(args []string, stdin io.Reader) (string, error) {
	switch len(args) {
	case 0:
	case 1:
		if args[0] != "-" {
			return args[0], nil
		}
	default:
		return "", errors.New("memory: pass one argument, or - to read stdin")
	}
	data, err := io.ReadAll(stdin)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func runMemoryShow(args []string, stdout io.Writer) (err error) {
	flags, agentDir, cwd, scope := memoryFlagSet("memory show", memory.ScopeRepo)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("memory show: usage: endmin-cli memory show [--agent-dir <path>] [--cwd <path>] [--scope user|repo]")
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	store, err := openMemory(*agentDir, *cwd)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	text, err := renderMemoryShow(store, chosen)
	if err != nil {
		return err
	}
	_, err = io.WriteString(stdout, text)
	return err
}

// renderMemoryShow prints everything one scope holds: the curated instructions,
// the path-scoped rules and the learned index. Topics are listed by slug only;
// memory_read in a session reads the full entry.
func renderMemoryShow(store *memory.Store, scope string) (string, error) {
	instructions, err := store.AllInstructions(scope)
	if err != nil {
		return "", err
	}
	rules, err := store.Rules(scope)
	if err != nil {
		return "", err
	}
	index, err := store.Index(scope)
	if err != nil {
		return "", err
	}
	lines := make([]string, 0, 8+len(rules)+len(index))
	lines = append(lines, "store: "+store.Path(), "scope: "+scope)
	if repo := store.Repo(); repo.ID != "" {
		lines = append(lines, "repo: "+repo.ID+" ("+repo.CanonicalRoot+")")
	}
	audiences := slices.Sorted(maps.Keys(instructions))
	lines = append(lines, fmt.Sprintf("instructions: %d", len(audiences)))
	for _, audience := range audiences {
		who := "every model"
		if audience != "" {
			who = audience
		}
		lines = append(lines, "- for "+who+":", strings.TrimSpace(instructions[audience]))
	}
	lines = append(lines, fmt.Sprintf("rules: %d", len(rules)))
	for _, rule := range rules {
		line := "- " + rule.Name
		if len(rule.Globs) > 0 {
			line += " (" + strings.Join(rule.Globs, ", ") + ")"
		}
		lines = append(lines, line+": "+oneLine(rule.Content))
	}
	lines = append(lines, fmt.Sprintf("index: %d", len(index)))
	for _, entry := range index {
		line := "- " + entry.Slug
		if entry.Title != "" && entry.Title != entry.Slug {
			line += " — " + entry.Title
		}
		if entry.Hook != "" {
			line += ": " + entry.Hook
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// oneLine flattens a multi-line value so a table of rules stays one line each.
func oneLine(text string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}

func runMemorySetInstructions(args []string, stdin io.Reader, stdout io.Writer) (err error) {
	flags, agentDir, cwd, scope := memoryFlagSet("memory set-instructions", memory.ScopeRepo)
	audience := flags.String("for", "", "workflow:<type> or role:<role>; default every model")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if a := strings.TrimSpace(*audience); a != "" && !strings.HasPrefix(a, memory.AudienceWorkflow) && !strings.HasPrefix(a, memory.AudienceRole) {
		return fmt.Errorf("memory set-instructions: --for is workflow:<type> or role:<role>, not %q", a)
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	text, err := readText(flags.Args(), stdin)
	if err != nil {
		return err
	}
	store, err := openMemory(*agentDir, *cwd)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	if err := store.SetInstructionsFor(chosen, strings.TrimSpace(*audience), text); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "instructions: %s scope now holds %d bytes\n", chosen, len(strings.TrimSpace(text)))
	return err
}

func runMemorySetRule(args []string, stdin io.Reader, stdout io.Writer) (err error) {
	flags, agentDir, cwd, scope := memoryFlagSet("memory set-rule", memory.ScopeRepo)
	name := flags.String("name", "", "rule name, unique within the scope")
	remove := flags.Bool("delete", false, "delete the named rule instead of writing it")
	var globs stringList
	flags.Var(&globs, "glob", "repository-relative glob the rule applies to, repeatable")
	if err := flags.Parse(args); err != nil {
		return err
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	ruleName := strings.TrimSpace(*name)
	if ruleName == "" {
		return errors.New("memory set-rule: --name is required")
	}
	store, err := openMemory(*agentDir, *cwd)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	if *remove {
		if flags.NArg() != 0 {
			return errors.New("memory set-rule: --delete takes no content")
		}
		if err := store.DeleteRule(chosen, ruleName); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "deleted rule %q from the %s scope\n", ruleName, chosen)
		return err
	}
	content, err := readText(flags.Args(), stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(content) == "" {
		return errors.New("memory set-rule: the rule content is empty")
	}
	rule := memory.Rule{Name: ruleName, Globs: slices.Clone(globs), Content: content}
	if err := store.SetRule(chosen, rule); err != nil {
		return err
	}
	detail := fmt.Sprintf("saved rule %q in the %s scope", ruleName, chosen)
	if len(rule.Globs) > 0 {
		detail += " for " + strings.Join(rule.Globs, ", ")
	}
	_, err = fmt.Fprintln(stdout, detail)
	return err
}

func runMemoryConsolidate(args []string, stdout io.Writer) (err error) {
	flags, agentDir, cwd, _ := memoryFlagSet("memory consolidate", memory.ScopeRepo)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("memory consolidate: usage: endmin-cli memory consolidate [--agent-dir <path>] [--cwd <path>]")
	}
	store, err := openMemory(*agentDir, *cwd)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	// The operator path has no model chain, so the store's deterministic
	// cap-trimming fallback folds the journal. memory_write stays the way to
	// curate what a model should read back.
	if err := store.Consolidate(context.Background(), "", nil); err != nil {
		return err
	}
	topics, err := store.Topics(memory.ScopeRepo)
	if err != nil {
		return err
	}
	meta, _, err := store.ReadMeta()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "consolidated: %d topics, %d pending runs, journal cleared\n", len(topics), meta.RunsSinceConsolidate)
	return err
}

func runMemoryClear(args []string, stdout io.Writer) (err error) {
	flags, agentDir, cwd, scope := memoryFlagSet("memory clear", "")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("memory clear: usage: endmin-cli memory clear --scope user|repo [--agent-dir <path>] [--cwd <path>]")
	}
	if strings.TrimSpace(*scope) == "" {
		return errors.New("memory clear: --scope user|repo is required")
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	store, err := openMemory(*agentDir, *cwd)
	if err != nil {
		return err
	}
	defer func() {
		err = errors.Join(err, store.Close())
	}()
	if err := store.Clear(chosen); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "cleared the %s scope\n", chosen)
	return err
}
