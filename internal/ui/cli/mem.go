package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/glossary"
	"github.com/sonroyaalmerol/endmin-cli/internal/settings"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/artifact"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/cold"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/segment"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/sessions"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	memorytools "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
)

const (
	memShowUsage            = "endmin mem show [--scope user|repo] [--agent-dir <path>] [--cwd <path>]"
	memReadUsage            = "endmin mem read <uri> [--rev N] [--heading <h>] [--offset N] [--limit N] [--agent-dir <path>] [--cwd <path>]"
	memDiffUsage            = "endmin mem diff <uri> [--from N] [--to M] [--other <uri>] [--agent-dir <path>] [--cwd <path>]"
	memCommitUsage          = "endmin mem commit <uri> [--expected-rev N] [--agent-dir <path>] [--cwd <path>] [<file|->]"
	memKVUsage              = "endmin mem kv get|set|delete|list [--scope user|repo] [--bucket rule|instruction|topic|state] [--agent-dir <path>] [--cwd <path>] [key] [value]"
	memRecallUsage          = "endmin mem recall <query> [--scope user|repo] [--limit N] [--agent-dir <path>] [--cwd <path>]"
	memSetInstructionsUsage = "endmin mem set-instructions [--scope user|repo] [--for workflow:<t>|role:<r>] [--agent-dir <path>] [--cwd <path>] [<text|->]"
	memSetRuleUsage         = "endmin mem set-rule [--scope user|repo] [--name <n>] [--glob <g>]... [--delete] [--agent-dir <path>] [--cwd <path>] [<content|->]"
	memConsolidateUsage     = "endmin mem consolidate [--agent-dir <path>] [--cwd <path>]"
	memClearUsage           = "endmin mem clear --scope user|repo [--agent-dir <path>] [--cwd <path>]"
	memCompactUsage         = "endmin mem compact [--age <duration>] [--agent-dir <path>] [--cwd <path>]"
	memVerifyUsage          = "endmin mem verify [--agent-dir <path>] [--cwd <path>]"
	memMigrateUsage         = "endmin mem migrate [--agent-dir <path>] [--cwd <path>]"
)

const memUsage = "mem commands:\n  " + memShowUsage +
	"\n  " + memReadUsage +
	"\n  " + memDiffUsage +
	"\n  " + memCommitUsage +
	"\n  " + memKVUsage +
	"\n  " + memRecallUsage +
	"\n  " + memSetInstructionsUsage +
	"\n  " + memSetRuleUsage +
	"\n  " + memConsolidateUsage +
	"\n  " + memClearUsage +
	"\n  " + memCompactUsage +
	"\n  " + memVerifyUsage +
	"\n  " + memMigrateUsage + `

Persistent memory lives under <agent-dir>/storage (--agent-dir, ENDMIN_DIR or ~/.endmin-cli),
never inside the project.
--cwd picks the working directory the repository identity is resolved from (default: the
current directory), so a worktree and its main checkout share the same repo memory.
--scope user is machine-wide, repo (the default) covers one repository.
commit, set-instructions and set-rule read stdin when the argument is - or absent.
--for narrows instructions to the sessions of one workflow type, such as workflow:ops, or the
workers of one role, such as role:technician, which also covers technician-linux and the rest.
clear requires an explicit --scope: it never wipes both scopes at once.
compact moves sealed segments older than --age into Parquet partitions.`

const (
	scopeFlagName    = "scope"
	limitFlagName    = "limit"
	kvDefaultBucket  = "state"
	compactAge       = 30 * 24 * time.Hour
	sessionsDirName  = "sessions"
	integrityHealthy = "ok"

	selectMigrations = `SELECT schema, version, applied_at FROM migrations ORDER BY schema, version`
	selectArtifacts  = `SELECT uri, rev, glossary_hash FROM artifacts ORDER BY uri`
)

func Mem(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(memUsage)
	}
	rest := args[1:]
	switch args[0] {
	case "show":
		return runMemShow(ctx, rest, stdout)
	case "read":
		return runMemRead(ctx, rest, stdout)
	case "diff":
		return runMemDiff(ctx, rest, stdout)
	case "commit":
		return runMemCommit(ctx, rest, stdin, stdout)
	case "kv":
		return runMemKV(ctx, rest, stdout)
	case "recall":
		return runMemRecall(ctx, rest, stdout)
	case "set-instructions":
		return runMemSetInstructions(ctx, rest, stdin, stdout)
	case "set-rule":
		return runMemSetRule(ctx, rest, stdin, stdout)
	case "consolidate":
		return runMemConsolidate(ctx, rest, stdout)
	case "clear":
		return runMemClear(ctx, rest, stdout)
	case "compact":
		return runMemCompact(ctx, rest, stdout)
	case "verify":
		return runMemVerify(ctx, rest, stdout)
	case "migrate":
		return runMemMigrate(ctx, rest, stdout)
	case "help", "-h", "--help":
		return errors.New(memUsage)
	}
	return fmt.Errorf("mem: unknown subcommand %q\n%s", args[0], memUsage)
}

type addressed struct {
	URI string `json:"uri"`
}

type readCall struct {
	addressed
	Rev     int64  `json:"rev"`
	Heading string `json:"heading"`
	Offset  int    `json:"offset"`
	Limit   int    `json:"limit"`
}

type diffCall struct {
	addressed
	FromRev int64  `json:"from_rev"`
	ToRev   int64  `json:"to_rev"`
	Other   string `json:"other_uri"`
}

type commitCall struct {
	addressed
	Content     string `json:"content"`
	ExpectedRev int64  `json:"expected_rev"`
}

type stateCall struct {
	Op     string `json:"op"`
	Scope  string `json:"scope"`
	Bucket string `json:"bucket"`
	Key    string `json:"key,omitempty"`
	Value  string `json:"value,omitempty"`
}

type recallCall struct {
	Query string `json:"query"`
	Scope string `json:"scope"`
	Limit int    `json:"limit"`
}

type toolCall interface {
	readCall | diffCall | commitCall | stateCall | recallCall
}

type memDirs struct {
	agentDir *string
	cwd      *string
}

func memFlagSet(name string) (*flag.FlagSet, memDirs) {
	flags, agentDir := Flags("mem " + name)
	cwd := flags.String("cwd", "", "working directory the repository identity resolves from")
	return flags, memDirs{agentDir: agentDir, cwd: cwd}
}

func scopeFlag(flags *flag.FlagSet, fallback string) *string {
	return flags.String(scopeFlagName, fallback, "memory scope: user or repo")
}

func parseInterspersed(flags *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		consumed := len(args) - flags.NArg()
		if flags.NArg() == 0 || consumed > 0 && args[consumed-1] == "--" {
			return append(positional, flags.Args()...), nil
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
}

func parseExactly(flags *flag.FlagSet, args []string, count int, usage string) ([]string, error) {
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return nil, err
	}
	if len(positional) != count {
		return nil, fmt.Errorf("%s: usage: %s", flags.Name(), usage)
	}
	return positional, nil
}

func (d memDirs) workDir() (string, error) {
	if dir := strings.TrimSpace(*d.cwd); dir != "" {
		return dir, nil
	}
	return os.Getwd()
}

func (d memDirs) withStore(ctx context.Context, fn func(*memory.Store, string) error) (err error) {
	dir, err := AgentDir(*d.agentDir)
	if err != nil {
		return err
	}
	workDir, err := d.workDir()
	if err != nil {
		return err
	}
	repo, err := memory.ResolveRepoID(ctx, workDir)
	if err != nil {
		return err
	}
	store, err := memory.Open(ctx, dir, repo)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, store.Close)
	store.SetEmbedder(memEmbedder(dir))
	return fn(store, workDir)
}

func memEmbedder(dir string) cold.Embedder {
	if _, err := os.Stat(filepath.Join(dir, settings.DBName)); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var embedder cold.Embedder
	err := WithStore(dir, func(store *settings.Store) (err error) {
		embedder, err = store.Embedder(nil)
		return err
	})
	if err != nil {
		slog.Warn("mem: recall matches words only", "error", err)
		return nil
	}
	return embedder
}

func (d memDirs) withEngine(ctx context.Context, open func(context.Context, string) (*storage.Engine, error), fn func(*storage.Engine) error) (err error) {
	dir, err := AgentDir(*d.agentDir)
	if err != nil {
		return err
	}
	engine, err := open(ctx, dir)
	if err != nil {
		return err
	}
	defer base.JoinErr(&err, engine.Close)
	return fn(engine)
}

func callTool[C toolCall](ctx context.Context, d memDirs, stdout io.Writer, tool string, call C) error {
	raw, err := json.Marshal(call)
	if err != nil {
		return err
	}
	return d.withStore(ctx, func(store *memory.Store, workDir string) error {
		session := memorytools.Session{Store: store, Root: memorytools.GlossaryRoot(workDir)}
		text, err := session.Call(ctx, tool, raw)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, strings.TrimRight(text, "\n"))
		return err
	})
}

func resolvedScope(raw string) (string, error) {
	switch strings.TrimSpace(raw) {
	case memory.ScopeUser:
		return memory.ScopeUser, nil
	case memory.ScopeRepo:
		return memory.ScopeRepo, nil
	}
	return "", fmt.Errorf("%w: %q, want user or repo", memory.ErrNoScope, raw)
}

func readText(args []string, stdin io.Reader) (string, error) {
	switch len(args) {
	case 0:
	case 1:
		if args[0] != "-" {
			return args[0], nil
		}
	default:
		return "", errors.New("mem: pass one argument, or - to read stdin")
	}
	data, err := io.ReadAll(stdin)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func runMemShow(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("show")
	scope := scopeFlag(flags, memory.ScopeRepo)
	if _, err := parseExactly(flags, args, 0, memShowUsage); err != nil {
		return err
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	return dirs.withStore(ctx, func(store *memory.Store, _ string) error {
		text, err := renderMemShow(store, chosen)
		if err != nil {
			return err
		}
		_, err = io.WriteString(stdout, text)
		return err
	})
}

func renderMemShow(store *memory.Store, scope string) (string, error) {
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
	lines := []string{"store: " + store.Path(), "scope: " + scope}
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
		lines = append(lines, rule.Line())
	}
	lines = append(lines, fmt.Sprintf("index: %d", len(index)))
	for _, entry := range index {
		lines = append(lines, entry.Line())
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func runMemRead(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("read")
	rev := flags.Int64("rev", 0, "revision to read, the latest by default")
	heading := flags.String("heading", "", "read only the section under this heading")
	offset := flags.Int("offset", 0, "first line to print")
	limit := flags.Int(limitFlagName, 0, "most lines to print")
	uri, err := parseExactly(flags, args, 1, memReadUsage)
	if err != nil {
		return err
	}
	return callTool(ctx, dirs, stdout, memorytools.ReadName, readCall{addressed: addressed{uri[0]}, Rev: *rev, Heading: *heading, Offset: *offset, Limit: *limit})
}

func runMemDiff(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("diff")
	from := flags.Int64("from", 0, "revision to compare from, the one before --to by default")
	to := flags.Int64("to", 0, "revision to compare to, the latest by default")
	other := flags.String("other", "", "second artifact URI to compare with")
	uri, err := parseExactly(flags, args, 1, memDiffUsage)
	if err != nil {
		return err
	}
	return callTool(ctx, dirs, stdout, memorytools.DiffName, diffCall{addressed: addressed{uri[0]}, FromRev: *from, ToRev: *to, Other: *other})
}

func runMemCommit(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	flags, dirs := memFlagSet("commit")
	expected := flags.Int64("expected-rev", 0, "revision this one replaces, 0 for a new artifact")
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return err
	}
	if len(positional) < 1 || len(positional) > 2 {
		return errors.New("mem commit: usage: " + memCommitUsage)
	}
	var content []byte
	if len(positional) == 2 && positional[1] != "-" {
		content, err = os.ReadFile(positional[1])
	} else {
		content, err = io.ReadAll(stdin)
	}
	if err != nil {
		return err
	}
	if len(content) == 0 {
		return errors.New("mem commit: the content is empty")
	}
	return callTool(ctx, dirs, stdout, memorytools.CommitName, commitCall{addressed: addressed{positional[0]}, Content: string(content), ExpectedRev: *expected})
}

func runMemKV(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("mem kv: usage: " + memKVUsage)
	}
	op := args[0]
	flags, dirs := memFlagSet("kv")
	scope := scopeFlag(flags, memory.ScopeRepo)
	bucket := flags.String("bucket", kvDefaultBucket, "rule, instruction, topic or state")
	positional, err := parseInterspersed(flags, args[1:])
	if err != nil {
		return err
	}
	if len(positional) > 2 || len(positional) == 2 && op != "set" {
		return errors.New("mem kv: usage: " + memKVUsage)
	}
	call := stateCall{Op: op, Scope: *scope, Bucket: *bucket}
	if len(positional) > 0 {
		call.Key = positional[0]
	}
	if len(positional) > 1 {
		call.Value = positional[1]
	}
	return callTool(ctx, dirs, stdout, memorytools.StateName, call)
}

func runMemRecall(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("recall")
	scope := scopeFlag(flags, "")
	limit := flags.Int(limitFlagName, 0, "most matches to print")
	query, err := parseExactly(flags, args, 1, memRecallUsage)
	if err != nil {
		return err
	}
	return callTool(ctx, dirs, stdout, memorytools.RecallName, recallCall{Query: query[0], Scope: *scope, Limit: *limit})
}

func runMemSetInstructions(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	flags, dirs := memFlagSet("set-instructions")
	scope := scopeFlag(flags, memory.ScopeRepo)
	audience := flags.String("for", "", "workflow:<type> or role:<role>; default every model")
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return err
	}
	who := strings.TrimSpace(*audience)
	if who != "" && !strings.HasPrefix(who, memory.AudienceWorkflow) && !strings.HasPrefix(who, memory.AudienceRole) {
		return fmt.Errorf("mem set-instructions: --for is workflow:<type> or role:<role>, not %q", who)
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	text, err := readText(positional, stdin)
	if err != nil {
		return err
	}
	return dirs.withStore(ctx, func(store *memory.Store, _ string) error {
		if err := store.SetInstructionsFor(chosen, who, text); err != nil {
			return err
		}
		_, err := fmt.Fprintf(stdout, "instructions: %s scope now holds %d bytes\n", chosen, len(strings.TrimSpace(text)))
		return err
	})
}

func runMemSetRule(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	flags, dirs := memFlagSet("set-rule")
	scope := scopeFlag(flags, memory.ScopeRepo)
	name := flags.String("name", "", "rule name, unique within the scope")
	remove := flags.Bool("delete", false, "delete the named rule instead of writing it")
	var globs Strings
	flags.Var(&globs, "glob", "repository-relative glob the rule applies to, repeatable")
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return err
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	ruleName := strings.TrimSpace(*name)
	if ruleName == "" {
		return errors.New("mem set-rule: --name is required")
	}
	if *remove {
		if len(positional) != 0 {
			return errors.New("mem set-rule: --delete takes no content")
		}
		return dirs.withStore(ctx, func(store *memory.Store, _ string) error {
			if err := store.DeleteRule(chosen, ruleName); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdout, "deleted rule %q from the %s scope\n", ruleName, chosen)
			return err
		})
	}
	content, err := readText(positional, stdin)
	if err != nil {
		return err
	}
	if strings.TrimSpace(content) == "" {
		return errors.New("mem set-rule: the rule content is empty")
	}
	rule := memory.Rule{Name: ruleName, Globs: slices.Clone(globs), Content: content}
	return dirs.withStore(ctx, func(store *memory.Store, _ string) error {
		if err := store.SetRule(chosen, rule); err != nil {
			return err
		}
		detail := fmt.Sprintf("saved rule %q in the %s scope", ruleName, chosen)
		if len(rule.Globs) > 0 {
			detail += " for " + strings.Join(rule.Globs, ", ")
		}
		_, err := fmt.Fprintln(stdout, detail)
		return err
	})
}

func runMemConsolidate(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("consolidate")
	if _, err := parseExactly(flags, args, 0, memConsolidateUsage); err != nil {
		return err
	}
	return dirs.withStore(ctx, func(store *memory.Store, _ string) error {
		topics, err := store.Topics(memory.ScopeRepo)
		if err != nil {
			return err
		}
		meta, _, err := store.ReadMeta()
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "%d topics, %d finished runs waiting; a session sums them up once there are three, as it has the models to do it\n", len(topics), meta.RunsSinceConsolidate)
		return err
	})
}

func runMemClear(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("clear")
	scope := scopeFlag(flags, "")
	if _, err := parseExactly(flags, args, 0, memClearUsage); err != nil {
		return err
	}
	if strings.TrimSpace(*scope) == "" {
		return errors.New("mem clear: --scope user|repo is required")
	}
	chosen, err := resolvedScope(*scope)
	if err != nil {
		return err
	}
	return dirs.withStore(ctx, func(store *memory.Store, _ string) error {
		if err := store.Clear(chosen); err != nil {
			return err
		}
		_, err := fmt.Fprintf(stdout, "cleared the %s scope\n", chosen)
		return err
	})
}

func runMemCompact(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("compact")
	age := flags.Duration("age", compactAge, "export only segments last written longer ago than this")
	if _, err := parseExactly(flags, args, 0, memCompactUsage); err != nil {
		return err
	}
	if *age < 0 {
		return fmt.Errorf("mem compact: --age %s is negative", *age)
	}
	agentDir, err := AgentDir(*dirs.agentDir)
	if err != nil {
		return err
	}
	embedder := memEmbedder(agentDir)
	return dirs.withEngine(ctx, storage.OpenEngine, func(engine *storage.Engine) error {
		partitions, err := engine.Cold.Export(ctx, time.Now(), *age)
		if err != nil {
			return err
		}
		if err := reportExport(stdout, partitions, *age); err != nil {
			return err
		}
		indexed, err := cold.NewRecall(engine.DB, filepath.Dir(engine.DB.Path()), embedder).IndexUnindexed(ctx, 0)
		if err != nil {
			return fmt.Errorf("mem compact: %w", err)
		}
		if indexed == 0 {
			return nil
		}
		_, err = fmt.Fprintf(stdout, "artifacts indexed for vector search: %d\n", indexed)
		return err
	})
}

func reportExport(stdout io.Writer, partitions []string, age time.Duration) error {
	if len(partitions) == 0 {
		_, err := fmt.Fprintf(stdout, "nothing to compact: no sealed segment is older than %s\n", age)
		return err
	}
	slices.Sort(partitions)
	_, err := fmt.Fprintf(stdout, "exported:\n%s\n", strings.Join(partitions, "\n"))
	return err
}

func runMemVerify(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("verify")
	if _, err := parseExactly(flags, args, 0, memVerifyUsage); err != nil {
		return err
	}
	workDir, err := dirs.workDir()
	if err != nil {
		return err
	}
	agentDir, err := AgentDir(*dirs.agentDir)
	if err != nil {
		return err
	}
	return dirs.withEngine(ctx, storage.OpenEngineReadOnly, func(engine *storage.Engine) error {
		if err := checkIntegrity(ctx, engine); err != nil {
			return err
		}
		if err := checkSegments(engine, agentDir); err != nil {
			return fmt.Errorf("mem verify: segments: %w", err)
		}
		if _, err := fmt.Fprintln(stdout, "database: ok\nsegments: ok"); err != nil {
			return err
		}
		return reportGlossaryStatus(ctx, engine, memorytools.GlossaryRoot(workDir), stdout)
	})
}

func checkLog(log *segment.Log) error {
	if err := log.Verify(); err != nil {
		return err
	}
	return log.Scan(segment.Location{}, func(segment.Location, segment.Record) error { return nil })
}

func checkSegments(engine *storage.Engine, agentDir string) error {
	if err := checkLog(engine.Log); err != nil {
		return err
	}
	for _, open := range []func(string) (*segment.Log, error){storage.OpenStreamLogReadOnly, storage.OpenMetricLogReadOnly} {
		log, err := open(agentDir)
		if err != nil {
			return err
		}
		if err := errors.Join(checkLog(log), log.Close()); err != nil {
			return err
		}
	}
	return nil
}

func queryRows(ctx context.Context, engine *storage.Engine, query string, visit func(*sql.Rows) error) error {
	return engine.DB.View(ctx, func(tx *sql.Tx) (err error) {
		rows, err := tx.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer base.JoinErr(&err, rows.Close)
		for rows.Next() {
			if err := visit(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	})
}

var errDatabaseDamaged = errors.New("mem verify: database")

func checkIntegrity(ctx context.Context, engine *storage.Engine) error {
	var problems []string
	err := queryRows(ctx, engine, `PRAGMA integrity_check`, func(rows *sql.Rows) error {
		var line string
		err := rows.Scan(&line)
		if line != integrityHealthy {
			problems = append(problems, line)
		}
		return err
	})
	if err != nil {
		return fmt.Errorf("mem verify: database: %w", err)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", errDatabaseDamaged, strings.Join(problems, "; "))
	}
	return nil
}

func reportGlossaryStatus(ctx context.Context, engine *storage.Engine, root string, stdout io.Writer) error {
	var stored []artifact.Revision
	var names []string
	err := queryRows(ctx, engine, selectArtifacts, func(rows *sql.Rows) error {
		var name string
		var revision artifact.Revision
		err := rows.Scan(&name, &revision.Rev, &revision.GlossaryHash)
		names, stored = append(names, name), append(stored, revision)
		return err
	})
	if err != nil {
		return fmt.Errorf("mem verify: artifacts: %w", err)
	}
	if _, err := fmt.Fprintf(stdout, "artifacts: %d\n", len(stored)); err != nil {
		return err
	}
	var current string
	if root != "" {
		if current, err = glossary.Hash(root); err != nil {
			return fmt.Errorf("mem verify: glossary: %w", err)
		}
	}
	for i, revision := range stored {
		status := "current"
		if current != revision.GlossaryHash {
			status = "stale"
		}
		if _, err := fmt.Fprintf(stdout, "- %s rev %d, glossary %s\n", names[i], revision.Rev, status); err != nil {
			return err
		}
	}
	return nil
}

func runMemMigrate(ctx context.Context, args []string, stdout io.Writer) error {
	flags, dirs := memFlagSet("migrate")
	if _, err := parseExactly(flags, args, 0, memMigrateUsage); err != nil {
		return err
	}
	if err := migrateAgentDir(ctx, dirs); err != nil {
		return fmt.Errorf("mem migrate: %w", err)
	}
	return dirs.withEngine(ctx, storage.OpenEngineReadOnly, func(engine *storage.Engine) error {
		return queryRows(ctx, engine, selectMigrations, func(rows *sql.Rows) error {
			var name string
			var version int
			var applied int64
			if err := rows.Scan(&name, &version, &applied); err != nil {
				return err
			}
			_, err := fmt.Fprintf(stdout, "%s v%d applied %s\n", name, version, time.Unix(applied, 0).UTC().Format(time.RFC3339))
			return err
		})
	})
}

func migrateAgentDir(ctx context.Context, dirs memDirs) error {
	dir, err := AgentDir(*dirs.agentDir)
	if err != nil {
		return err
	}
	if err := WithStore(dir, func(*settings.Store) error { return nil }); err != nil {
		return err
	}
	if err := dirs.withStore(ctx, func(*memory.Store, string) error { return nil }); err != nil {
		return err
	}
	runStore, err := workflow.Open(dir, nil)
	if err != nil {
		return err
	}
	if err := runStore.Close(); err != nil {
		return err
	}
	saved := &sessions.Store{Dir: filepath.Join(dir, sessionsDirName)}
	if _, err := saved.List("", true); err != nil {
		return err
	}
	return core.MigrateRuns(dir)
}
