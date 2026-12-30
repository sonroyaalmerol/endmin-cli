package toolloop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/sandbox"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/fstools"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gitinspect"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/projcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/tooldef"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/verify"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/waituntil"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/web"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	EditFileToolName   = fstools.EditFileToolName
	GlobFilesToolName  = fstools.GlobFilesToolName
	GrepSearchToolName = fstools.GrepSearchToolName
	ReadFileToolName   = fstools.ReadFileToolName

	ReadLineClippedNote = fstools.ReadLineClippedNote

	editsKey = fstools.EditsKey

	ReadToolName = "read"
	// maxCaptureBytes is how much of a command's output is kept; past it the
	// output is gone, so the note says to write it to a file instead.
	maxCaptureBytes    = tooldef.MaxCaptureBytes
	CaptureDroppedNote = tooldef.CaptureDroppedNote
	ListToolName       = guard.List
	EditToolName       = "edit"
	WriteToolName      = guard.Write
	DetachRefusal      = "run_program runs a program to its end and kills whatever it leaves running, so &, nohup, setsid and disown cannot keep a process alive. Start a long-lived process, such as a server or watcher, with the background tool, look at it with action output and end it with action stop. To run commands side by side and wait for all of them, end the script with wait."

	GitInspectToolName   = guard.GitInspect
	ProjectCheckToolName = guard.ProjectCheck
	RunScriptToolName    = guard.RunScript
	RunProgramToolName   = gorun.RunProgramCall

	exitCodePrefix = verify.ExitCodePrefix

	OldStringAbsent     = tooldef.OldStringAbsent
	NoTestsRanReport    = projcheck.NoTestsRanReport
	NoTestMatchedReport = verify.NoTestMatchedReport
	NoGrepMatches       = "[0 matches in "
	NoGlobMatches       = "[0 of 0 matches"

	maxListingLines = 2000
)

var (
	ErrMountReadOnly  = tooldef.ErrMountReadOnly
	ErrGitInspectPath = gitinspect.ErrPath
)

// The tools this package names, for prompts to name them.
func init() {
	prompt.Tools(BreakCheckToolName, EditFileToolName, GlobFilesToolName, GrepSearchToolName, ReadFileToolName, ReadToolName, ListToolName, EditToolName, WriteToolName, RunProgramToolName, BackgroundToolName, GitInspectToolName, ProjectCheckToolName, RunScriptToolName, SubmitToolName, WaitUntilToolName, WebSearchToolName, WebFetchToolName)
}

type gateKey struct{}

// withGate lets a tool that runs commands put hidden values into them.
func withGate(ctx context.Context, gate *modelio.Gate) context.Context {
	return context.WithValue(ctx, gateKey{}, gate)
}

// mayHoldPlaceholder is a cheap first look. No character of a placeholder is
// escaped in JSON, so it works on raw arguments too.
func mayHoldPlaceholder(text string) bool { return strings.Contains(text, "{{") }

func quotePattern(_ int, value string) (string, error) { return regexp.QuoteMeta(value), nil }

// notFound is how bash, dash and busybox say a command's program is missing.
var notFound = regexp.MustCompile(`(?m)^(?:\S*/)?(?:bash|dash|ash|sh)(?:\.exe)?: (?:line )?(?:\d+: )?([\w.+-]+): (?:command )?not found\r?$`)

// missingPrograms has the host install what a command's shell did not find,
// and is what to tell the model. The command is not run again: the part of it
// before the missing program may have changed something.
func missingPrograms(ctx context.Context, result process.RunResult) string {
	var asked []string
	note := ""
	for _, text := range []string{result.Stderr, result.Stdout} {
		for _, found := range notFound.FindAllStringSubmatch(text, -1) {
			name := found[1]
			if slices.Contains(asked, name) {
				continue
			}
			asked = append(asked, name)
			if _, err := exec.LookPath(name); err == nil {
				continue
			}
			if err := base.EnsureProgram(ctx, name); err != nil {
				note += fmt.Sprintf("\n%s did not run (%v). Do not report what it would have checked as passed.", name, err)
			} else {
				note += fmt.Sprintf("\n%s was missing and is installed now. Run the command again.", name)
			}
		}
	}
	return note
}

func builtinTools(w workspace) []Tool {
	writeTools := w
	writeTools.focus = new(verify.Focus)
	writeTools.write = true
	localTools := w
	localTools.outside = nil
	tools := []Tool{
		listTool(w),
		writeTool(writeTools),
		runProgramTool(writeTools),
		readFileTool(w),
		globFilesTool(w),
		grepSearchTool(w),
		editFileTool(writeTools),
		gitInspectTool(localTools),
		projectCheckTool(writeTools),
		breakCheckTool(writeTools),
		runScriptTool(writeTools),
		waitTool(localTools),
	}
	if w.background != nil {
		tools = append(tools, backgroundTool(writeTools))
	}
	return tools
}

type listArgs struct {
	Size bool   `json:"size,omitempty"`
	Path string `json:"path,omitempty"`
}

var listDescription = prompt.New("toolloop/ls", `List a directory inside the workspace. Directories carry a trailing slash. For a single file, set size to true to get its exact byte count without reading its contents.`)

func listTool(w workspace) Tool {
	return Tool{
		Name:        ListToolName,
		Parallel:    true,
		Description: listDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"},"size":{"type":"boolean"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed listArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if key, fsys, ok := w.mountKey(parsed.Path); ok {
				if parsed.Size {
					return fileSize(fs.Stat(fsys, key))
				}
				entries, err := fs.ReadDir(fsys, key)
				if err != nil {
					return "", err
				}
				names := make([]string, 0, len(entries))
				for _, entry := range entries {
					name := entry.Name()
					if entry.IsDir() {
						name += "/"
					}
					names = append(names, name)
					if len(names) >= maxListingLines {
						break
					}
				}
				return strings.Join(names, "\n"), nil
			}
			resolved, err := w.resolve(ctx, parsed.Path, true)
			if err != nil {
				return "", err
			}
			if parsed.Size {
				size, err := fileSize(os.Stat(resolved))
				return size, w.nearest(resolved, err)
			}
			entries, err := os.ReadDir(resolved)
			if err != nil {
				return "", w.nearest(resolved, err)
			}
			names := make([]string, 0, len(entries))
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() {
					name += "/"
				}
				names = append(names, name)
				if len(names) >= maxListingLines {
					break
				}
			}
			return strings.Join(names, "\n"), nil
		},
	}
}

func fileSize(info fs.FileInfo, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("size requires a regular file")
	}
	return strconv.FormatInt(info.Size(), 10) + " bytes", nil
}

type writeArgs struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

var writeDescription = prompt.New("toolloop/write", `Write a file inside the workspace, creating parent directories. The content replaces the file.`)

func writeTool(w workspace) Tool {
	return Tool{
		Name:        WriteToolName,
		Description: writeDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["path","content"],"properties":{"path":{"type":"string"},"content":{"type":"string"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed writeArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if _, _, ok := w.mountKey(parsed.Path); ok {
				return "", fmt.Errorf("%w: %s", ErrMountReadOnly, parsed.Path)
			}
			resolved, err := w.resolve(ctx, parsed.Path, false)
			if err != nil {
				return "", err
			}
			before, err := os.ReadFile(resolved)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
			if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
				return "", err
			}
			ledger := edit.From(ctx)
			result, err := ledger.Write(resolved, parsed.Path, string(before), parsed.Content)
			if err != nil {
				return "", err
			}
			content, note := result.Text, result.Note
			if err := os.WriteFile(resolved, []byte(content), 0o644); err != nil {
				return "", err
			}
			ledger.Note(resolved, content)
			return fmt.Sprintf("wrote %s (%d bytes)", parsed.Path, len(content)) + note + codecheck.Note(parsed.Path, string(before), content) + prosecheck.Note(parsed.Path, string(before), content) + ledger.Check(string(before), content), nil
		},
	}
}

func WorkspaceTools(root string, opts ...WorkspaceOption) ([]Tool, error) {
	workspace, err := newWorkspace(root)
	if err != nil {
		return nil, err
	}
	for _, option := range opts {
		if option != nil {
			option(&workspace)
		}
	}
	return builtinTools(workspace), nil
}

const SubmitToolName = "submit_output"

type Submission struct {
	Markdown string          `json:"markdown"`
	Outcome  string          `json:"outcome"`
	Value    json.RawMessage `json:"value,omitempty"`
}

type ViolationError struct {
	Violations []spec.Violation
}

func (e *ViolationError) Error() string {
	lines := make([]string, 0, len(e.Violations))
	for _, violation := range e.Violations {
		lines = append(lines, "- "+violation.Detail)
	}
	return "submit_output was rejected:\n" + strings.Join(lines, "\n")
}

var submitOutputDescription = prompt.New("toolloop/submit_output", "Finish the stage by submitting its output. The output is saved only when the {{.Schema}} schema accepts it; "+
	"{{if .Headings}}the markdown must hold a non-empty `## {{.Headings}}` section{{else}}no headings are required{{end}}"+
	"{{if .HasValue}}; its value, when sent, must match the value schema{{end}} and the outcome must be one of: {{.Outcomes}}.",
	"Schema", "Headings", "HasValue", "Outcomes")

func submitTool(schema spec.Schema) Tool {
	return Tool{
		Name:        SubmitToolName,
		Description: submitDescription(schema),
		Parameters:  submitParameters(schema),
	}
}

func submitDescription(schema spec.Schema) prompt.Text {
	return submitOutputDescription.With(map[string]any{
		"Schema":   schema.Name,
		"Headings": strings.Join(schema.Headings, "`, `## "),
		"HasValue": !schema.Value.IsZero(),
		"Outcomes": strings.Join(schema.OutcomeEnum(), ", "),
	})
}

func submitParameters(schema spec.Schema) json.RawMessage {
	enum, err := json.Marshal(schema.OutcomeEnum())
	if err != nil {
		enum = []byte("[]")
	}
	properties := fmt.Sprintf(`"markdown":{"type":"string"},"outcome":{"type":"string","enum":%s}`, enum)
	if !schema.Value.IsZero() {
		properties += fmt.Sprintf(`,"value":%s`, schema.Value.Raw())
	}
	return json.RawMessage(fmt.Sprintf(
		`{"type":"object","additionalProperties":false,"required":["markdown","outcome"],"properties":{%s}}`,
		properties,
	))
}

func submitRepairHint(schema spec.Schema) string {
	if len(schema.Headings) == 0 {
		return fmt.Sprintf("Submit again with an allowed outcome (%s).", strings.Join(schema.OutcomeEnum(), ", "))
	}
	return fmt.Sprintf(
		"Submit again with the headings %s and an allowed outcome (%s).",
		strings.Join(schema.Headings, ", "),
		strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func decodeSubmission(args json.RawMessage) (Submission, error) {
	var submission Submission
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&submission); err != nil {
		return Submission{}, fmt.Errorf("the submit_output arguments are not valid: %w", err)
	}
	return submission, nil
}

const (
	defaultCommandTimeout = tooldef.DefaultCommandTimeout
	maxCommandTimeout     = tooldef.MaxCommandTimeout
)

type runScriptArgs struct {
	Code      string   `json:"code"`
	Args      []string `json:"args,omitempty"`
	Stdin     string   `json:"stdin,omitempty"`
	Write     bool     `json:"write,omitempty"`
	Roots     []string `json:"roots,omitempty"`
	TimeoutMS int      `json:"timeoutMs"`
}

func runScriptTool(w workspace) Tool {
	return Tool{
		ToolSpec: runScriptSpec(),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed runScriptArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if strings.TrimSpace(parsed.Code) == "" {
				return "", errors.New("the code is empty")
			}
			timeout := defaultCommandTimeout
			if parsed.TimeoutMS > 0 {
				timeout = min(time.Duration(parsed.TimeoutMS)*time.Millisecond, maxCommandTimeout)
			}
			scoped := w
			scoped.write = parsed.Write
			roots, err := scoped.scriptRoots(ctx, parsed.Roots)
			if err != nil {
				return "", err
			}
			req := gorun.Request{Code: parsed.Code, Args: parsed.Args, Stdin: parsed.Stdin, ReadOnly: !parsed.Write, Roots: roots, Call: scriptHost(ctx)}
			result, err := gorun.Exec(ctx, w.root, w.env, req, timeout, maxCaptureBytes)
			if err != nil {
				return "", err
			}
			report := verify.CommandReport(result) + tooldef.CappedNote(parsed.TimeoutMS, maxCommandTimeout, result.ContextErr)
			if result.Code != 0 || result.ContextErr != nil {
				if strings.Contains(result.Stderr, `import "os/exec" is not allowed`) {
					report += "\nCall a read tool with tool(name, argsJSON) instead."
				}
				return "", errors.New(report)
			}
			return report, nil
		},
	}
}

type programArgs struct {
	Argv []string          `json:"argv,omitempty"`
	Cwd  string            `json:"cwd,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
}

type runProgramArgs struct {
	programArgs
	Stdin     string `json:"stdin,omitempty"`
	TimeoutMS int    `json:"timeoutMs,omitempty"`
	Measure   bool   `json:"measure,omitempty"`
}

type preparedProgram struct {
	dir, line   string
	argv, env   []string
	stdin       []byte
	guardNotice []string
	approved    bool
}

// context frees a command the user approved from the policy it would run under.
func (p preparedProgram) context(ctx context.Context) context.Context {
	if p.approved {
		return sandbox.Unconfined(ctx)
	}
	return ctx
}

func (w workspace) prepareProgram(ctx context.Context, call programArgs, stdin string) (preparedProgram, error) {
	line, err := program.CommandLine(call.Env, call.Argv)
	if err != nil {
		return preparedProgram{}, err
	}
	if err := program.RefuseInlineShell(call.Argv); err != nil {
		return preparedProgram{}, err
	}
	fed := program.Fed(line, stdin)
	dir, assessed := w.root, fed
	if call.Cwd != "" {
		if dir, err = w.resolve(ctx, call.Cwd, true); err != nil {
			return preparedProgram{}, err
		}
		if assessed, err = program.In(dir, fed); err != nil {
			return preparedProgram{}, err
		}
	}
	approved := false
	approve := w.approve
	if approve != nil {
		approve = func(ctx context.Context, command string, assessed shell.Assessment) error {
			err := w.approve(ctx, command, assessed)
			approved = err == nil
			return err
		}
	}
	if err := guard.Allow(ctx, w.root, w.agentDir, shell.Sh, assessed, approve); err != nil {
		return preparedProgram{}, err
	}
	notices, deny := guard.Check(w.guard, fed)
	if deny {
		return preparedProgram{}, errors.New(strings.Join(notices, "\n"))
	}
	prepared := preparedProgram{dir: dir, line: line, guardNotice: notices, approved: approved}
	gate, _ := ctx.Value(gateKey{}).(*modelio.Gate)
	restore := func(text string) (string, error) {
		if !mayHoldPlaceholder(text) {
			return text, nil
		}
		return gate.FromModel(modelio.Output{Text: text})
	}
	prepared.argv = make([]string, len(call.Argv))
	for i, arg := range call.Argv {
		if prepared.argv[i], err = restore(arg); err != nil {
			return preparedProgram{}, err
		}
	}
	env := make(map[string]string, len(call.Env))
	for name, value := range call.Env {
		if env[name], err = restore(value); err != nil {
			return preparedProgram{}, err
		}
	}
	prepared.env = program.Environ(w.env, env)
	if stdin != "" {
		text, err := restore(stdin)
		if err != nil {
			return preparedProgram{}, err
		}
		prepared.stdin = []byte(text)
	}
	return prepared, nil
}

var runProgramText = runProgramDescription.With(map[string]any{"HiddenNote": tooldef.HiddenNote})

var runProgramDescription = prompt.New("toolloop/run_program", `Run one program with its arguments, without a shell: {{lit "argv[0]"}} is the program, and pipes, redirects, globs and variables are not interpreted. Inline shell scripts such as sh -c are refused; use {{tool "run_script"}} for logic. It runs to its end in the workspace root, or in cwd, and what it leaves running is killed then: start long-lived processes with {{tool "background"}}.{{.HiddenNote}}`, "HiddenNote")

func runProgramTool(w workspace) Tool {
	return Tool{
		ToolSpec: llm.ToolSpec{
			Name:        RunProgramToolName,
			Description: runProgramText,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["argv"],"properties":{"argv":{"type":"array","minItems":1,"items":{"type":"string"}},"cwd":{"type":"string"},"env":{"type":"object","additionalProperties":{"type":"string"}},"stdin":{"type":"string"},"timeoutMs":{"type":"integer","minimum":1},"measure":{"type":"boolean","description":"Report wall time, startup included"}}}`),
		},
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed runProgramArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if _, scripted := ctx.Value(scriptRunKey{}).(*scriptRun); scripted && parsed.Measure {
				return "", ErrScriptMeasure
			}
			if guard.Detaches(program.Line(args)) {
				return "", errors.New(DetachRefusal)
			}
			prepared, err := w.prepareProgram(ctx, parsed.programArgs, parsed.Stdin)
			if err != nil {
				return "", err
			}
			ctx = prepared.context(ctx)
			w := w
			w.env = prepared.env
			output, err := w.execute(ctx, execution{dir: prepared.dir, argv: prepared.argv, stdin: prepared.stdin, timeoutMS: parsed.TimeoutMS, measure: parsed.Measure})
			if err != nil {
				return "", err
			}
			if ran, ok := ctx.Value(scriptRunKey{}).(*scriptRun); ok {
				ran.diagnostics = strings.Join(append(prepared.guardNotice, ran.diagnostics), "\n")
				return output, nil
			}
			if len(prepared.guardNotice) > 0 {
				return strings.Join(prepared.guardNotice, "\n") + "\n" + output, nil
			}
			return output, nil
		},
	}
}

type execution struct {
	dir       string
	argv      []string
	stdin     []byte
	timeoutMS int
	measure   bool
}

func (w workspace) execute(ctx context.Context, run execution) (string, error) {
	timeout := defaultCommandTimeout
	if run.timeoutMS > 0 {
		timeout = time.Duration(run.timeoutMS) * time.Millisecond
	}
	timeout = min(timeout, maxCommandTimeout)
	var start time.Time
	if run.measure {
		start = time.Now()
	}
	result, err := process.RunCommandInput(ctx, run.dir, run.argv, w.env, timeout, maxCaptureBytes, run.stdin)
	if err != nil {
		return "", err
	}
	if ran, ok := ctx.Value(scriptRunKey{}).(*scriptRun); ok {
		return ran.record(ctx, result), nil
	}
	report := verify.CommandReport(result)
	report += missingPrograms(ctx, result) + tooldef.CappedNote(run.timeoutMS, maxCommandTimeout, result.ContextErr)
	if run.measure {
		return "wall time (including startup): " + time.Since(start).String() + "\n" + report, nil
	}
	return report, nil
}

type checkSlotKey = projcheck.SlotKey

type checkSlot = projcheck.Slot

func gitInspectTool(w workspace) Tool { return GitInspectTool(w.root, w.env, nil, nil) }

func GitInspectTool(root string, env []string, allow, named func(string) bool) Tool {
	return gitinspect.Tool(root, env, allow, named)
}

func UnreadNote(names []string) string { return tooldef.UnreadNote(names) }

func projectCheckTool(w workspace) Tool {
	return projcheck.Tool(projcheck.Workspace{Focus: w.focus, Root: w.root, Env: w.env, Selector: w.checkSelector, TouchedProjects: w.touchedProjects})
}

var (
	EditFileArgKeys        = fstools.EditFileArgKeys
	GlobFilesArgKeys       = fstools.GlobFilesArgKeys
	GlobFilesRequiredKeys  = fstools.GlobFilesRequiredKeys
	GrepSearchArgKeys      = fstools.GrepSearchArgKeys
	GrepSearchRequiredKeys = fstools.GrepSearchRequiredKeys
	ReadFileArgKeys        = fstools.ReadFileArgKeys
	ReadFileRequiredKeys   = fstools.ReadFileRequiredKeys
)

func EditFileRequiredKeys(input map[string]any) []string { return fstools.EditFileRequiredKeys(input) }

func EditPaths(args json.RawMessage) []string { return fstools.EditPaths(args) }

func InputEditPaths(input map[string]any) []string { return fstools.InputEditPaths(input) }

func InputReader(files map[string]string, sourceRead func(path string, line, limit int) (string, error)) Tool {
	return fstools.InputReader(files, sourceRead)
}

type fileAccess struct{ w workspace }

func (a fileAccess) Root() string { return a.w.root }

func (a fileAccess) Resolve(ctx context.Context, arg string) (string, error) {
	return a.w.resolve(ctx, arg, true)
}

func (a fileAccess) ResolveRead(ctx context.Context, arg string) (string, error) {
	return a.w.resolveRead(ctx, arg)
}

func (a fileAccess) Nearest(path string, err error) error { return a.w.nearest(path, err) }

func (a fileAccess) Relative(path string) string { return a.w.relative(path) }

func (a fileAccess) RelativeTo(base, path string) string { return relativePath(base, path) }

func (a fileAccess) RootFor(path string) string { return a.w.rootFor(path) }

func (a fileAccess) Within(path string) bool { return a.w.within(path) }

func (a fileAccess) Hidden(path string) bool { return a.w.hidden(path) }

func (a fileAccess) MountKey(arg string) (string, fs.FS, bool) { return a.w.mountKey(arg) }

func (a fileAccess) MountPrefix() string { return a.w.mount.Prefix }

func editFileTool(w workspace) Tool { return fstools.EditFileTool(fileAccess{w}) }

func globFilesTool(w workspace) Tool { return fstools.GlobFilesTool(fileAccess{w}) }

func grepSearchTool(w workspace) Tool { return fstools.GrepSearchTool(fileAccess{w}) }

func readFileTool(w workspace) Tool { return fstools.ReadFileTool(fileAccess{w}) }

const (
	WebSearchToolName = web.WebSearchToolName
	WebFetchToolName  = web.WebFetchToolName
	WebBraveKeyEnv    = web.WebBraveKeyEnv
)

var (
	ErrWebScheme     = web.ErrWebScheme
	ErrWebStatus     = web.ErrWebStatus
	ErrWebEmptyQuery = web.ErrWebEmptyQuery
	ErrWebNoResults  = web.ErrWebNoResults
)

type WebClient = web.WebClient

func NewWebClient() *WebClient { return web.NewWebClient() }

const WaitUntilToolName = waituntil.WaitUntilToolName

var (
	ErrWaitMode     = waituntil.ErrWaitMode
	ErrWaitNone     = waituntil.ErrWaitNone
	ErrWaitURLOnly  = waituntil.ErrWaitURLOnly
	ErrWaitSeconds  = waituntil.ErrWaitSeconds
	ErrWaitCommand  = waituntil.ErrWaitCommand
	ErrWaitReadOnly = waituntil.ErrWaitReadOnly
	ErrWaitShell    = waituntil.ErrWaitShell
	ErrWaitStopped  = waituntil.ErrWaitStopped
	ErrWaitTimeout  = waituntil.ErrWaitTimeout
)

func waitTool(w workspace) Tool {
	return waituntil.Tool(waituntil.Workspace{Root: w.root, AgentDir: w.agentDir, Env: w.env, Guard: w.guard, Approve: w.approve})
}

const BreakCheckToolName = verify.BreakCheckToolName

type (
	MutationOutcome = verify.MutationOutcome
	Restoration     = verify.Restoration
	MutationResult  = verify.MutationResult
)

const (
	MutationNotRun       = verify.MutationNotRun
	MutationPassed       = verify.MutationPassed
	MutationFailed       = verify.MutationFailed
	MutationNoTests      = verify.MutationNoTests
	MutationInconclusive = verify.MutationInconclusive

	RestorationNotNeeded = verify.RestorationNotNeeded
	RestorationDone      = verify.RestorationDone
	RestorationFailed    = verify.RestorationFailed
)

func breakCheckTool(w workspace) Tool {
	return verify.BreakCheckTool(verify.Workspace{
		Focus: w.focus,
		Root:  w.root,
		Env:   w.env,
		Mounted: func(path string) bool {
			_, _, mounted := w.mountKey(path)
			return mounted
		},
		Resolve: func(ctx context.Context, path string) (string, error) {
			return w.resolve(ctx, path, true)
		},
		OnMutation: w.onMutation,
	})
}

func CommandSucceeded(text string) bool { return verify.CommandSucceeded(text) }

func NativeCheck(argsJSON string) bool { return verify.NativeCheck(argsJSON) }

func NoTestRan(stdout string) bool { return verify.NoTestRan(stdout) }

func DecodeArgs(args json.RawMessage, target any) error { return tooldef.DecodeArgs(args, target) }

// ReadSkillName is the tool that reads a skill.
const ReadSkillName = "read_skill"

// ReadSkillArgs is shared by the tool and metrics so both accept the same fields.
type ReadSkillArgs struct{ Name, Path string }

// SkillOf is the skill a read_skill call reads, empty for any other call.
func SkillOf(tool string, args []byte) string {
	if tool != ReadSkillName {
		return ""
	}
	var in ReadSkillArgs
	if DecodeArgs(args, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Name)
}
