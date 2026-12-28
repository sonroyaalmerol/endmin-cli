package toolloop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/verify"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

type scriptHostKey struct{}

func WithScriptHost(ctx context.Context, host gorun.Dispatcher) context.Context {
	return context.WithValue(ctx, scriptHostKey{}, host)
}

func InScript(ctx context.Context) bool {
	return ctx.Value(scriptHostKey{}) != nil
}

func scriptHost(ctx context.Context) gorun.Dispatcher {
	host, _ := ctx.Value(scriptHostKey{}).(gorun.Dispatcher)
	if host == nil {
		return nil
	}
	return func(ctx context.Context, name string, args json.RawMessage) (string, int, error) {
		if name != gorun.RunProgramCall && !slices.Contains(scriptCallable, name) {
			return "", 1, fmt.Errorf("%w: %s. It can call %s", ErrScriptTool, name, strings.Join(scriptCallable, ", "))
		}
		if name != RunProgramToolName {
			return host(ctx, name, args)
		}
		ran := &scriptRun{}
		stdout, code, err := host(context.WithValue(ctx, scriptRunKey{}, ran), name, args)
		if err != nil || !ran.finished {
			return stdout, code, err
		}
		if ran.failed {
			err = errors.New(ran.diagnostics)
		}
		return stdout, ran.code, err
	}
}

type scriptRunKey struct{}

type scriptRun struct {
	finished, failed bool
	code             int
	diagnostics      string
}

func (r *scriptRun) record(ctx context.Context, result process.RunResult) string {
	stdout := strings.TrimRight(result.Stdout, "\n")
	r.finished, r.code = true, result.Code
	r.failed = result.Code != 0 || result.ContextErr != nil || result.Dropped
	missing := missingPrograms(ctx, result)
	result.Stdout = ""
	r.diagnostics = verify.CommandReport(result) + missing
	return stdout
}

func FailScriptRun(ctx context.Context, reason string) bool {
	ran, ok := ctx.Value(scriptRunKey{}).(*scriptRun)
	if !ok || !ran.finished {
		return false
	}
	ran.failed = true
	ran.diagnostics += reason
	return true
}

func ScreenScriptDiagnostics(ctx context.Context, screen func(string) string) {
	if ran, ok := ctx.Value(scriptRunKey{}).(*scriptRun); ok {
		ran.diagnostics = screen(ran.diagnostics)
	}
}

var scriptCallable = []string{ReadFileToolName, ListToolName, GlobFilesToolName, GrepSearchToolName, GitInspectToolName, guard.History, guard.OpsExec}

var runScriptDescription = prompt.New("toolloop/run_script", `Prefer Yaegi for custom processing over inline Python. Go statements auto-import {{.Packages}}. Full package main programs use explicit imports. No os/exec or network. Scripts reach only the workspace, TMPDIR and the directories in roots. Read-only by default. Writes require write=true in Execute. {{if .Callable}}tool(name, argsJSON) returns (text, code, err) from {{.Callable}}, when you have that tool, so filter results here and print only what matters. {{end}}{{if .Program}}{{.Program}} {{end}}Example: {{.Example}}`, "Packages", "Callable", "Program", "Example")

var runScriptProgramDescription = prompt.New("toolloop/run_script_program", "run(argv...) runs a program, when you may run one: text is the program's stdout alone and code its exit code, and a failed program sets err, which holds its stderr.")

func scriptDescription(offered func(name string) bool) prompt.Text {
	program := ""
	if offered(RunProgramToolName) {
		rendered, err := runScriptProgramDescription.Render()
		if err != nil {
			panic(err)
		}
		program = rendered
	}
	example := pureScriptExample
	if offered(GitInspectToolName) {
		example = gitScriptExample
	}
	callable := slices.DeleteFunc(slices.Clone(scriptCallable), func(name string) bool { return !offered(name) })
	return runScriptDescription.With(map[string]any{
		"Packages": strings.Join(gorun.SnippetPackages(), ", "),
		"Callable": strings.Join(callable, ", "),
		"Program":  program,
		"Example":  example,
	})
}

var unfittedScriptDescription = sync.OnceValue(func() prompt.Text {
	return scriptDescription(func(string) bool { return true })
})

func FitDescription(tool Tool, offered func(name string) bool) Tool {
	if tool.Name == RunScriptToolName {
		tool.Description = scriptDescription(offered)
	}
	return tool
}

func runScriptSpec() llm.ToolSpec {
	return llm.ToolSpec{
		Name:        RunScriptToolName,
		Description: unfittedScriptDescription(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["code"],"properties":{"code":{"type":"string"},"args":{"type":"array","items":{"type":"string"},"description":"Literal os.Args[1:]"},"stdin":{"type":"string","description":"Text for os.Stdin"},"write":{"type":"boolean","default":false},"roots":{"type":"array","items":{"type":"string"},"description":"Directories outside the workspace to open. The script reaches every file in them"},"timeoutMs":{"type":"integer","minimum":1}}}`),
	}
}

const pureScriptExample = `{"code":"matches, err := filepath.Glob(\"*\"); if err != nil { panic(err) }; fmt.Println(strings.Join(matches, \"\\n\"))"}`

const gitScriptExample = `{"code":"log, _, err := tool(\"` + GitInspectToolName + `\", \"{\\\"action\\\":\\\"log\\\"}\"); if err != nil { panic(err) }; for _, line := range strings.Split(log, \"\\n\") { if strings.Contains(line, \"fix\") { fmt.Println(line) } }"}`

var (
	ErrScriptRoot   = errors.New("roots")
	ErrNotDirectory = errors.New("not a directory")
	ErrScriptTool   = errors.New("a script cannot call this tool")

	ErrScriptMeasure = errors.New("measure is not for a script, which times a call with time.Now and time.Since")
)

func (w workspace) scriptRoots(ctx context.Context, roots []string) ([]string, error) {
	if !w.write && holdsTemp(w.root) {
		return nil, gorun.ErrWorkspaceHoldsTemp
	}
	dirs := make([]string, 0, len(roots))
	for _, root := range roots {
		dir, err := w.scriptRoot(root)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrScriptRoot, err)
		}
		dirs = append(dirs, dir)
	}
	mode := guard.MountReadAccess
	if w.write {
		mode = guard.MountWriteAccess
	}
	for i, dir := range dirs {
		if err := w.checkAccess(ctx, roots[i], dir, mode); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrScriptRoot, err)
		}
	}
	return dirs, nil
}

func holdsTemp(dir string) bool {
	return fspath.Within(fspath.ResolveLenient(dir), fspath.ResolveLenient(os.TempDir()))
}

func (w workspace) scriptRoot(root string) (string, error) {
	target := fspath.ExpandHome(strings.TrimSpace(root))
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	dir, err := fspath.ResolveExisting(target)
	if err != nil {
		return "", err
	}
	if !w.within(dir) && w.agentDir != "" && fspath.Within(dir, fspath.ResolveLenient(w.agentDir)) {
		return "", fmt.Errorf("%s holds the agent directory; name a narrower directory", root)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is %w", root, ErrNotDirectory)
	}
	if !w.write && holdsTemp(dir) {
		return "", gorun.ErrRootHoldsTemp
	}
	return dir, nil
}
