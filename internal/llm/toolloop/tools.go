package toolloop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/program"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/projectcheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
)

const (
	ReadToolName = "read"
	// maxCaptureBytes is how much of a command's output is kept; past it the
	// output is gone, so the note says to write it to a file instead.
	maxCaptureBytes    = 16 << 20
	CaptureDroppedNote = "[Output past 16 MiB was not kept. Write it to a file and read or search that.]"
	ListToolName       = guard.List
	EditToolName       = "edit"
	WriteToolName      = guard.Write
	DetachRefusal      = "run_program runs a program to its end and kills whatever it leaves running, so &, nohup, setsid and disown cannot keep a process alive. Start a long-lived process, such as a server or watcher, with the background tool, look at it with action output and end it with action stop. To run commands side by side and wait for all of them, end the script with wait."

	GitInspectToolName   = guard.GitInspect
	ProjectCheckToolName = guard.ProjectCheck
	RunScriptToolName    = guard.RunScript
	RunProgramToolName   = gorun.RunProgramCall

	exitCodePrefix = "exit code: "

	OldStringAbsent     = "the old string does not occur"
	NoTestsRanReport    = "no tests ran, check the filter and test discovery"
	NoTestMatchedReport = "pass, but no test matched: check the run pattern"
	NoGrepMatches       = "[0 matches in "
	NoGlobMatches       = "[0 of 0 matches"

	defaultGitLogLimit = 20
	defaultGitRef      = "HEAD"
	maxGitLogLimit     = 200
	maxCheckFailLines  = 200
	gitOldSide         = "a/"
	gitNewSide         = "b/"
	gitSideSep         = " b/"

	maxGrepFileBytes = 1 << 20
	maxListingLines  = 2000
	searchSkipDir    = ".git"
)

var (
	ErrMountReadOnly    = errors.New("toolloop: the workflow store is read-only for this tool")
	ErrGitInspectPath   = errors.New("toolloop: that path is outside the paths git_inspect can read")
	errGitInspectRef    = errors.New("ref must name a commit, not an option")
	errGitInspectAction = errors.New("unknown action")
)

type Mount struct {
	Prefix string
	FS     fs.FS
}

func WithMount(prefix string, fsys fs.FS) *Mount {
	if fsys == nil {
		return nil
	}
	return &Mount{Prefix: filepath.Clean(prefix), FS: fsys}
}

type workspace struct {
	root     string
	addDirs  []string
	agentDir string
	mount    *Mount
	guard    string
	env      []string
	outside  guard.Outside
	write    bool
	// approve decides about commands of high risk; nil refuses them.
	approve         guard.Approval
	background      *Background
	checkSelector   projectcheck.Selector
	touchedProjects func(context.Context) []projectcheck.Command
	onMutation      func(MutationResult)
}

type WorkspaceOption func(*workspace)

// WithShellApproval has a person approve commands of high risk and above; a
// workspace without it refuses them.
func WithShellApproval(approve guard.Approval) WorkspaceOption {
	return func(w *workspace) {
		w.approve = approve
	}
}

func WithMounted(mount *Mount) WorkspaceOption {
	return func(w *workspace) { w.mount = mount }
}

func WithAgentDir(dir string) WorkspaceOption {
	return func(w *workspace) { w.agentDir = dir }
}

func WithAddDirs(dirs []string) WorkspaceOption {
	return func(w *workspace) {
		normalized := fspath.NormalizeDirs(dirs)
		resolved := make([]string, 0, len(normalized))
		for _, dir := range normalized {
			resolved = append(resolved, fspath.ResolveLenient(dir))
		}
		w.addDirs = resolved
	}
}

func WithBackground(background *Background) WorkspaceOption {
	return func(w *workspace) {
		w.background = background
	}
}

func WithShellGuard(mode string) WorkspaceOption {
	return func(w *workspace) {
		w.guard = mode
	}
}

func WithOutside(outside guard.Outside) WorkspaceOption {
	return func(w *workspace) {
		w.outside = outside
	}
}

func (w workspace) checkPath(ctx context.Context, arg, resolved string) error {
	mode := guard.ReadAccess
	if w.write {
		mode = guard.WriteAccess
	}
	return w.checkAccess(ctx, arg, resolved, mode)
}

func (w workspace) checkAccess(ctx context.Context, arg, resolved string, mode guard.Access) error {
	if w.within(resolved) {
		return nil
	}
	if w.outside == nil {
		return w.escape(arg)
	}
	if err := w.outside(ctx, resolved, mode); err != nil {
		return fmt.Errorf("%w. %w", w.escape(arg), err)
	}
	return nil
}

func (w workspace) escape(arg string) error {
	return fmt.Errorf("%w: %s; %s", ErrPathEscape, arg, w.allowedRoots())
}

func (w workspace) hidden(path string) bool {
	if w.agentDir == "" || fspath.Within(w.root, path) {
		return false
	}
	return fspath.Within(w.agentDir, path)
}

func (w workspace) within(path string) bool {
	if fspath.Within(w.root, path) {
		return true
	}
	if w.hidden(path) {
		return false
	}
	for _, dir := range w.addDirs {
		if fspath.Within(dir, path) {
			return true
		}
	}
	return false
}

func (w workspace) rootFor(path string) string {
	if fspath.Within(w.root, path) {
		return w.root
	}
	for _, dir := range w.addDirs {
		if fspath.Within(dir, path) {
			return dir
		}
	}
	return w.root
}

func (w workspace) allowedRoots() string {
	roots := append([]string{w.root}, w.addDirs...)
	if len(roots) == 1 {
		return fmt.Sprintf("the allowed root is %s", roots[0])
	}
	return "the allowed roots are " + strings.Join(roots, ", ")
}

func (w workspace) withMount(mount *Mount) workspace {
	if mount == nil || mount.FS == nil {
		return w
	}
	w.mount = mount
	return w
}

func (w workspace) mountKey(arg string) (string, fs.FS, bool) {
	if w.mount == nil || w.mount.FS == nil {
		return "", nil, false
	}
	target := fspath.ExpandHome(strings.TrimPrefix(strings.TrimSpace(arg), "@"))
	if target == "" {
		target = "."
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return "", nil, false
	}
	cleaned := filepath.Clean(absolute)
	if rel, ok := w.mount.FS.(interface{ Rel(string) (string, bool) }); ok {
		if key, ok := rel.Rel(cleaned); ok {
			return cmp.Or(key, "."), w.mount.FS, true
		}
		return "", nil, false
	}
	rel, err := filepath.Rel(w.mount.Prefix, cleaned)
	if err != nil {
		return "", nil, false
	}
	key := filepath.ToSlash(rel)
	switch {
	case key == ".":
		return ".", w.mount.FS, true
	case key == "..", strings.HasPrefix(key, "../"):
		return "", nil, false
	}
	return key, w.mount.FS, true
}

func newWorkspace(dir string) (workspace, error) {
	abs, err := fspath.Cwd(dir)
	if err != nil {
		return workspace{}, fmt.Errorf("toolloop: resolve the workspace: %w", err)
	}
	resolved, err := fspath.ResolveExisting(abs)
	if err != nil {
		return workspace{}, fmt.Errorf("%w: %s: %w", ErrNoWorkspace, dir, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return workspace{}, fmt.Errorf("%w: %s: %w", ErrNoWorkspace, dir, err)
	}
	if !info.IsDir() {
		return workspace{}, fmt.Errorf("%w: %s is not a directory", ErrNoWorkspace, dir)
	}
	return workspace{root: resolved}, nil
}

func (w workspace) resolve(ctx context.Context, arg string, mustExist bool) (string, error) {
	target := fspath.ExpandHome(strings.TrimSpace(arg))
	if target == "" {
		target = "."
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(w.root, target)
	}
	if mustExist {
		resolved, err := fspath.ResolveUnder(w.root, target, false)
		if err != nil {
			return "", err
		}
		if err := w.checkPath(ctx, arg, resolved); err != nil {
			return "", err
		}
		return resolved, nil
	}
	resolved, err := fspath.ResolveUnder(w.root, target, true)
	if err != nil {
		resolved = target
	}
	if err := w.checkPath(ctx, arg, resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// resolveRead is resolve for a read, which may also open a text saved whole
// when a tool result was cut.
func (w workspace) resolveRead(ctx context.Context, arg string) (string, error) {
	if target := filepath.Clean(strings.TrimSpace(arg)); spill.Readable(target) {
		return target, nil
	}
	return w.resolve(ctx, arg, true)
}

// maxNearest is how many names an error about a missing path lists.
const maxNearest = 40

// nearest adds to the error of a path that does not exist what the closest
// directory that does exist holds, so the next guess is no guess.
func (w workspace) nearest(path string, err error) error {
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for dir := filepath.Dir(path); w.within(dir); dir = filepath.Dir(dir) {
		entries, readErr := os.ReadDir(dir)
		if errors.Is(readErr, fs.ErrNotExist) {
			continue
		}
		if readErr != nil || len(entries) == 0 {
			return err
		}
		names := make([]string, 0, min(len(entries), maxNearest)+1)
		for _, entry := range entries[:min(len(entries), maxNearest)] {
			name := entry.Name()
			if entry.IsDir() {
				name += "/"
			}
			names = append(names, name)
		}
		if more := len(entries) - maxNearest; more > 0 {
			names = append(names, fmt.Sprintf("and %d more", more))
		}
		return fmt.Errorf("%w. The closest directory that exists is %s, with: %s", err, w.relative(dir), strings.Join(names, ", "))
	}
	return err
}

func (w workspace) relative(path string) string {
	return relativePath(w.root, path)
}

func relativePath(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if runtime.GOOS == "windows" && (err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		if retried, retryErr := filepath.Rel(fspath.ResolveLenient(root), fspath.ResolveLenient(path)); retryErr == nil {
			relative, err = retried, nil
		}
	}
	if err != nil {
		return path
	}
	return filepath.ToSlash(relative)
}

func builtinTools(w workspace) []Tool {
	writeTools := w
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

// argOptions decode tool arguments as encoding/json does, refusing fields
// the tool does not have. They are joined once: joining allocates.
var argOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false), jsonv2.RejectUnknownMembers(true))

func DecodeArgs(args json.RawMessage, target any) error {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if err := jsonv2.Unmarshal(trimmed, target, argOptions); err != nil {
		var field *jsonv2.SemanticError
		if errors.Is(err, jsonv2.ErrUnknownName) && errors.As(err, &field) && field.GoType != nil && field.GoType.Kind() == reflect.Struct {
			names := argumentNames(field.GoType)
			if len(names) > 0 {
				return fmt.Errorf("the tool arguments are not valid: unknown field %q, valid fields: %s", field.JSONPointer.LastToken(), strings.Join(names, ", "))
			}
		}
		return fmt.Errorf("the tool arguments are not valid: %w", err)
	}
	return nil
}

func argumentNames(t reflect.Type) []string {
	var names []string
	for _, f := range reflect.VisibleFields(t) {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" || f.Anonymous && name == "" {
			continue
		}
		names = append(names, cmp.Or(name, f.Name))
	}
	return names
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
	defaultCommandTimeout = 2 * time.Minute
	maxCommandTimeout     = 10 * time.Minute
	// A check of a whole project takes minutes on a small machine.
	defaultCheckTimeout = 10 * time.Minute
	maxCheckTimeout     = 15 * time.Minute
)

// killedByTimeout ends the report of a command that ran out of time.
const killedByTimeout = "command killed: timeout. It ran past its time limit, so this is no result. Set a higher timeoutMs, or run less at once, such as one package or one test."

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
			report := commandReport(result)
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
	if err := guard.Allow(ctx, w.root, w.agentDir, shell.Sh, assessed, w.approve); err != nil {
		return preparedProgram{}, err
	}
	notices, deny := guard.Check(w.guard, fed)
	if deny {
		return preparedProgram{}, errors.New(strings.Join(notices, "\n"))
	}
	prepared := preparedProgram{dir: dir, line: line, guardNotice: notices}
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

var runProgramText = runProgramDescription.With(map[string]any{"HiddenNote": hiddenNote})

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
	report := commandReport(result)
	report += missingPrograms(ctx, result)
	if run.measure {
		return "wall time (including startup): " + time.Since(start).String() + "\n" + report, nil
	}
	return report, nil
}

func commandReport(result process.RunResult) string {
	parts := make([]string, 0, 4)
	if out := strings.TrimRight(result.Stdout, "\n"); out != "" {
		parts = append(parts, out)
	}
	if errOut := strings.TrimRight(result.Stderr, "\n"); errOut != "" {
		parts = append(parts, "stderr:\n"+errOut)
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		parts = append(parts, killedByTimeout)
	} else if result.ContextErr != nil {
		parts = append(parts, "command killed: "+result.ContextErr.Error())
	}
	if result.Dropped {
		parts = append(parts, CaptureDroppedNote)
	}
	parts = append(parts, exitCodePrefix+strconv.Itoa(result.Code))
	return strings.Join(parts, "\n")
}

type gitInspectArgs struct {
	Action string   `json:"action"`
	Ref    string   `json:"ref,omitempty"`
	Paths  []string `json:"paths,omitempty"`
	Staged bool     `json:"staged,omitempty"`
	Stat   bool     `json:"stat,omitempty"`
	Limit  int      `json:"limit,omitempty"`
}

var gitInspectText = gitInspectDescription.With(map[string]any{"LogLimit": defaultGitLogLimit, "Ref": defaultGitRef})

var gitInspectDescription = prompt.New("toolloop/git_inspect", `Inspect the repository with git, read-only. status: short status with branch. diff: working tree changes (staged for the index, ref to compare against a commit, stat for a summary). log: one line per commit, newest first (limit, default {{.LogLimit}}). show: one commit (ref, default {{.Ref}}), as a stat summary unless paths narrow it. file: exact text at ref (default {{.Ref}}) for one path. tree: list paths at ref, including files deleted locally. Use relative slash paths.`, "LogLimit", "Ref")

func gitInspectTool(w workspace) Tool {
	return GitInspectTool(w.root, w.env, nil)
}

func GitInspectTool(root string, env []string, allow func(string) bool) Tool {
	return Tool{
		ToolSpec: llm.ToolSpec{
			Name:        GitInspectToolName,
			Description: gitInspectText,
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":["status","diff","log","show","file","tree"]},"ref":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"staged":{"type":"boolean"},"stat":{"type":"boolean"},"limit":{"type":"integer","minimum":1}}}`),
		},
		Parallel: true,
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args gitInspectArgs
			if err := DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			out, err := gitInspect(ctx, git.Open(root, git.WithEnv(env)), args, allow)
			if err != nil {
				return "", err
			}
			if args.Action == "file" || args.Action == "tree" {
				return out, nil
			}
			out = strings.TrimRight(out, "\n")
			if out == "" {
				return "(no output)", nil
			}
			return out, nil
		},
	}
}

func gitInspect(ctx context.Context, g *git.Git, args gitInspectArgs, allow func(string) bool) (string, error) {
	ref := strings.TrimSpace(args.Ref)
	if strings.HasPrefix(ref, "-") {
		return "", errGitInspectRef
	}
	switch args.Action {
	case "file", "tree":
		if allow != nil {
			if err := checkGitCommitRefs(ctx, g, ref); err != nil {
				return "", err
			}
		}
		if strings.Contains(ref, ":") {
			return "", errors.New("use ref for the commit and paths for file names")
		}
		for _, name := range args.Paths {
			if !fs.ValidPath(name) || name == "." || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\:") {
				return "", errors.New("use workspace-relative slash paths without . or ..")
			}
		}
		if args.Action == "file" {
			if len(args.Paths) != 1 {
				return "", errors.New("file needs exactly one path")
			}
			if allow != nil && !allow(args.Paths[0]) {
				return "", fmt.Errorf("%w: %s", ErrGitInspectPath, args.Paths[0])
			}
			data, err := g.FileAt(ctx, cmp.Or(ref, defaultGitRef), args.Paths[0])
			if err != nil {
				return "", err
			}
			if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				return "", errors.New("git file is not UTF-8 text")
			}
			return string(data), nil
		}
		if allow != nil {
			if err := checkGitPathAllow(ctx, g, ref, args.Paths, allow); err != nil {
				return "", err
			}
		}
		names, err := g.TreeFiles(ctx, cmp.Or(ref, defaultGitRef))
		if err != nil {
			return "", err
		}
		if len(args.Paths) > 0 {
			filtered := names[:0]
			for _, name := range names {
				for _, prefix := range args.Paths {
					if name == prefix || strings.HasPrefix(name, prefix+"/") {
						filtered = append(filtered, name)
						break
					}
				}
			}
			names = filtered
		}
		if allow != nil {
			filtered := names[:0]
			for _, name := range names {
				if allow(name) {
					filtered = append(filtered, name)
				}
			}
			names = filtered
		}
		return strings.Join(names, "\n"), nil
	case "status":
		if allow != nil {
			if err := checkGitPathAllow(ctx, g, "", args.Paths, allow); err != nil {
				return "", err
			}
		}
		branch, err := g.Branch(ctx)
		if err != nil {
			branch = "HEAD (no commits yet)"
		}
		entries, err := g.Status(ctx, args.Paths...)
		if allow != nil {
			filtered := entries[:0]
			for _, entry := range entries {
				if allow(entry.Path) && (entry.From == "" || allow(entry.From)) {
					filtered = append(filtered, entry)
				}
			}
			entries = filtered
		}
		return git.StatusText(branch, entries), err
	case "diff":
		if allow != nil {
			if ref != "" {
				if err := checkGitCommitRefs(ctx, g, ref); err != nil {
					return "", err
				}
			}
			if err := checkGitPathAllow(ctx, g, ref, args.Paths, allow); err != nil {
				return "", err
			}
		}
		opts := git.DiffOptions{From: ref, Cached: args.Staged, Paths: args.Paths}
		if args.Stat {
			stats, err := g.DiffStat(ctx, opts)
			if allow != nil {
				filtered := stats[:0]
				for _, stat := range stats {
					if allow(stat.Path) {
						filtered = append(filtered, stat)
					}
				}
				stats = filtered
			}
			return git.StatText(stats), err
		}
		out, err := g.Diff(ctx, opts)
		if allow != nil {
			out = filterGitPatch(out, allow)
		}
		return out, err
	case "log":
		limit := args.Limit
		if limit <= 0 {
			limit = defaultGitLogLimit
		}
		commits, err := g.Log(ctx, ref, min(limit, maxGitLogLimit))
		var b base.TextBuffer
		for _, c := range commits {
			if len(c.Refs) > 0 {
				b.Addf("%s (%s) %s\n", c.Hash[:min(len(c.Hash), 7)], strings.Join(c.Refs, ", "), c.Subject)
				continue
			}
			b.Addf("%s %s\n", c.Hash[:min(len(c.Hash), 7)], c.Subject)
		}
		return b.String(), err
	case "show":
		if allow != nil {
			if err := checkGitCommitRefs(ctx, g, ref); err != nil {
				return "", err
			}
			if err := checkGitPathAllow(ctx, g, ref, args.Paths, allow); err != nil {
				return "", err
			}
		}
		stat := args.Stat || len(args.Paths) == 0
		if allow != nil && stat {
			header, stats, err := g.ShowStat(ctx, cmp.Or(ref, defaultGitRef), args.Paths...)
			if err != nil {
				return "", err
			}
			filtered := stats[:0]
			for _, stat := range stats {
				if allow(stat.Path) {
					filtered = append(filtered, stat)
				}
			}
			return header + git.StatText(filtered), nil
		}
		out, err := g.Show(ctx, cmp.Or(ref, defaultGitRef), stat, args.Paths...)
		if allow != nil {
			out = filterGitPatch(out, allow)
		}
		return out, err
	}
	return "", fmt.Errorf("%w %q: use status, diff, log, show, file or tree", errGitInspectAction, args.Action)
}

func checkGitCommitRefs(ctx context.Context, g *git.Git, ref string) error {
	ref = cmp.Or(ref, defaultGitRef)
	if strings.Contains(ref, ":") {
		return fmt.Errorf("%w: ref %q must name a commit", ErrGitInspectPath, ref)
	}
	parts := []string{ref}
	if left, right, ok := cutGitRange(ref); ok {
		parts = []string{cmp.Or(left, defaultGitRef), cmp.Or(right, defaultGitRef)}
	}
	for _, part := range parts {
		if _, err := g.ResolveCommit(ctx, part); err != nil {
			return fmt.Errorf("%w: ref %q: %w", ErrGitInspectPath, part, err)
		}
	}
	return nil
}

func cutGitRange(ref string) (string, string, bool) {
	for _, sep := range []string{"...", ".."} {
		if left, right, ok := strings.Cut(ref, sep); ok {
			return left, right, true
		}
	}
	return "", "", false
}

func checkGitPathAllow(ctx context.Context, g *git.Git, ref string, paths []string, allow func(string) bool) error {
	for _, path := range paths {
		if allow(path) || gitPathIsDir(ctx, g, ref, path) {
			continue
		}
		return fmt.Errorf("%w: %s", ErrGitInspectPath, path)
	}
	return nil
}

func gitPathIsDir(ctx context.Context, g *git.Git, ref, path string) bool {
	if path == "." || filepath.IsLocal(path) {
		if info, err := os.Stat(filepath.Join(g.Dir, filepath.FromSlash(path))); err == nil {
			return info.IsDir()
		}
	}
	names, err := g.TreeFiles(ctx, cmp.Or(ref, defaultGitRef))
	if err != nil {
		return false
	}
	for _, name := range names {
		if name == path {
			return false
		}
		if strings.HasPrefix(name, path+"/") {
			return true
		}
	}
	return false
}

func filterGitPatch(out string, allow func(string) bool) string {
	var b base.TextBuffer
	var section base.TextBuffer
	inSection, inHunk, hasPath, reject := false, false, false, false
	flush := func() {
		if inSection && hasPath && !reject {
			b.Add(section.String())
		}
		section = base.TextBuffer{}
		inSection, inHunk, hasPath, reject = false, false, false, false
	}
	checkPath := func(path string) {
		if path == "/dev/null" {
			return
		}
		hasPath = true
		if !allow(path) {
			reject = true
		}
	}
	addPath := func(raw, prefix string) {
		raw = strings.TrimRight(raw, "\r\n")
		raw = strings.TrimSuffix(raw, "\t")
		path, ok := unquoteGitPath(raw)
		if !ok {
			hasPath, reject = true, true
			return
		}
		checkPath(strings.TrimPrefix(path, prefix))
	}
	start := func(line string) {
		flush()
		inSection = true
		section.Add(line)
	}
	for line := range strings.Lines(out) {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			start(line)
			left, right, ok := splitDiffGitPaths(strings.TrimRight(line[len("diff --git "):], "\r\n"))
			if !ok || !strings.HasPrefix(left, gitOldSide) || !strings.HasPrefix(right, gitNewSide) {
				reject = true
				continue
			}
			checkPath(strings.TrimPrefix(left, gitOldSide))
			checkPath(strings.TrimPrefix(right, gitNewSide))
			continue
		case strings.HasPrefix(line, "diff --cc "):
			start(line)
			addPath(strings.TrimRight(line[len("diff --cc "):], "\r\n"), "")
			continue
		case strings.HasPrefix(line, "diff --combined "):
			start(line)
			addPath(strings.TrimRight(line[len("diff --combined "):], "\r\n"), "")
			continue
		}
		if !inSection {
			b.Add(line)
			continue
		}
		section.Add(line)
		if inHunk {
			continue
		}
		switch {
		case strings.HasPrefix(line, "@@ "), strings.HasPrefix(line, "@@@ "):
			inHunk = true
		case strings.HasPrefix(line, "--- "):
			addPath(line[len("--- "):], gitOldSide)
		case strings.HasPrefix(line, "+++ "):
			addPath(line[len("+++ "):], gitNewSide)
		case strings.HasPrefix(line, "rename from "):
			addPath(line[len("rename from "):], "")
		case strings.HasPrefix(line, "rename to "):
			addPath(line[len("rename to "):], "")
		}
	}
	flush()
	return b.String()
}

func unquoteGitPath(raw string) (string, bool) {
	if !strings.HasPrefix(raw, `"`) {
		return raw, true
	}
	value, tail, ok := cutGitQuoted(raw)
	if !ok || tail != "" {
		return "", false
	}
	return value, true
}

func cutGitQuoted(raw string) (string, string, bool) {
	for i := 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			value, err := strconv.Unquote(raw[:i+1])
			if err != nil {
				return "", "", false
			}
			return value, raw[i+1:], true
		}
	}
	return "", "", false
}

func splitDiffGitPaths(rest string) (string, string, bool) {
	if strings.HasPrefix(rest, `"`) {
		left, tail, ok := cutGitQuoted(rest)
		if !ok || !strings.HasPrefix(tail, " ") {
			return "", "", false
		}
		right := strings.TrimPrefix(tail, " ")
		if strings.HasPrefix(right, `"`) {
			value, remainder, ok := cutGitQuoted(right)
			if !ok || remainder != "" {
				return "", "", false
			}
			right = value
		}
		if right == "" {
			return "", "", false
		}
		return left, right, true
	}
	first, matches := -1, 0
	for offset := 0; offset < len(rest); {
		i := strings.Index(rest[offset:], gitSideSep)
		if i < 0 {
			break
		}
		i += offset
		left, right := rest[:i], rest[i+1:]
		if strings.HasPrefix(left, gitOldSide) && strings.HasPrefix(right, gitNewSide) {
			if first < 0 {
				first = i
			}
			matches++
			if left[2:] == right[2:] {
				return left, right, true
			}
		}
		offset = i + 1
	}
	if matches == 1 {
		return rest[:first], rest[first+1:], true
	}
	if i := strings.Index(rest, ` "`); i > 0 && strings.HasPrefix(rest[i+1:], `"`+gitNewSide) {
		right, tail, ok := cutGitQuoted(rest[i+1:])
		if ok && tail == "" {
			return rest[:i], right, true
		}
	}
	return "", "", false
}

var projectCheckDescription = prompt.New("toolloop/project_check", `Run a native project check. Use kind list for detected targets. Nested projects you changed are checked together with the root. Without root targets, kind test runs every nested suite. Set dir to a listed workspace-relative project directory and runner to disambiguate mixed projects. Use a python runner for unittest. Missing runners use the host installer when available. Use kind prepare with a runner to request it without running project code. For test, run filters names with go, cargo, pytest or node. Omit run for a full suite. Go also accepts packages, race, vet and read-only fmt. Set scope instead of packages and run to check only what your changes affect or what failed before, with go, cargo, pytest or node; a check narrowed this way is not the final one. Use the shell for unsupported flags and benchmarks.`)

type checkSlotKey struct{}

type checkSlot struct{ result *projectcheck.Result }

const goTestJSONFlag = "-json"

func isGoTest(argv []string) bool {
	return len(argv) > 1 && argv[0] == "go" && argv[1] == projectcheck.KindTest
}

func checkResult(root, kind string, argv []string, run *process.RunResult) projectcheck.Result {
	checked := projectcheck.Result{
		Kind:     kind,
		Status:   projectcheck.StatusPassed,
		Complete: !interrupted(*run),
		Root:     root,
	}
	if isGoTest(argv) {
		run.Stdout = checked.ReadGoTests(run.Stdout)
	} else if kind == projectcheck.KindTest {
		checked.ReadNativeTests(argv[0], run.Stdout+"\n"+run.Stderr)
	}
	switch {
	case kind == projectcheck.KindTest && noTests(argv[0], *run):
		checked.Status = projectcheck.StatusEmpty
	case run.Code != 0 || run.ContextErr != nil:
		checked.Status = projectcheck.StatusFailed
		checked.Diagnostics = projectcheck.ParseDiags(run.Stdout+"\n"+run.Stderr, root)
	case kind == projectcheck.KindTest && isGoTest(argv) && checked.Passed == 0:
		checked.Status = projectcheck.StatusEmpty
	}
	return checked
}

func projectCheckTool(w workspace) Tool {
	return Tool{
		ToolSpec: llm.ToolSpec{
			Name:        ProjectCheckToolName,
			Description: projectCheckDescription.Text(),
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"type":"string","enum":["list","prepare","build","lint","test","typecheck","vet","fmt"]},"dir":{"type":"string","minLength":1},"runner":{"type":"string","enum":["go","cargo","npm","make","task","pytest","node","python","python3"]},"packages":{"type":"array","items":{"type":"string"}},"run":{"type":"string"},"race":{"type":"boolean"},"scope":{"type":"string","enum":["impacted","previously_failed","changed_packages"]},"timeoutMs":{"type":"integer","minimum":1}}}`),
		},
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args projectcheck.Request
			if err := DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			args.Kind = cmp.Or(args.Kind, args.Action)
			dir, err := projectcheck.Directory(w.root, args.Dir)
			if err != nil {
				return "", err
			}
			if args.Kind == "list" {
				return projectcheck.List(dir), nil
			}
			if args.Kind == "prepare" {
				switch args.Runner {
				case "go", "cargo", "npm", "make", "task", "pytest", "node", "python", "python3":
					if err := base.EnsureProgram(ctx, args.Runner); err != nil {
						return "", err
					}
					return args.Runner + " is available", nil
				default:
					return "", errors.New("prepare requires a supported runner")
				}
			}
			if dir == w.root && args.Kind != projectcheck.KindFmt && args.Run == "" && len(args.Packages) == 0 && args.Scope == "" {
				return w.fullCheck(ctx, args)
			}
			return w.runProjectCheck(ctx, args, dir)
		},
	}
}

// fullCheck runs a check of the root with the same check of each nested project
// the change touches. Without checks at the root it runs every nested suite.
func (w workspace) fullCheck(ctx context.Context, args projectcheck.Request) (string, error) {
	var requests []projectcheck.Request
	switch {
	case len(projectcheck.Detect(w.root)) > 0:
		var touched []projectcheck.Command
		if w.touchedProjects != nil {
			touched = w.touchedProjects(ctx)
		}
		if len(touched) == 0 {
			return w.runProjectCheck(ctx, args, w.root)
		}
		requests = append([]projectcheck.Request{args}, projectcheck.OfKind(touched, args.Kind)...)
	case args.Runner == "" && args.Kind == projectcheck.KindTest && !args.Race:
		projects, err := projectcheck.Projects(w.root)
		if err != nil {
			return "", err
		}
		requests = projectcheck.OfKind(slices.DeleteFunc(projects, func(cmd projectcheck.Command) bool { return cmd.Kind != projectcheck.KindTest }), args.Kind)
	default:
		return w.runProjectCheck(ctx, args, w.root)
	}
	if len(requests) == 0 {
		return "", errors.New("no matching test check for runner in the workspace")
	}
	return w.checkEach(ctx, args, requests)
}

func (w workspace) checkEach(ctx context.Context, args projectcheck.Request, requests []projectcheck.Request) (string, error) {
	var report base.TextBuffer
	combined := projectcheck.Result{Kind: args.Kind, Status: projectcheck.StatusPassed, Complete: true, Root: w.root}
	for _, request := range requests {
		request.TimeoutMS = args.TimeoutMS
		dir, err := projectcheck.Directory(w.root, request.Dir)
		if err != nil {
			return "", err
		}
		project := request.Dir
		request.Dir = ""
		var slot checkSlot
		text, err := w.runProjectCheck(context.WithValue(ctx, checkSlotKey{}, &slot), request, dir)
		if ctx.Err() != nil || project == "" && err != nil {
			return "", cmp.Or(err, ctx.Err())
		}
		if err != nil {
			// The other projects still tell something when one cannot run.
			text, slot.result = "could not run: "+err.Error(), &projectcheck.Result{Status: projectcheck.StatusFailed}
		}
		one := slot.result
		if one == nil {
			return "", errors.New("missing project check result")
		}
		report.Addf("%s: %s\n", cmp.Or(project, "."), text)
		combined.Passed += one.Passed
		combined.Failed += one.Failed
		combined.Skipped += one.Skipped
		combined.Complete = combined.Complete && one.Complete
		if combined.Status != projectcheck.StatusFailed && one.Status != projectcheck.StatusPassed {
			combined.Status = one.Status
		}
		for i := range one.FailedTests {
			one.FailedTests[i].Dir = project
		}
		left := projectcheck.MaxCheckEntries - len(combined.FailedTests)
		combined.FailedTests = append(combined.FailedTests, one.FailedTests[:min(len(one.FailedTests), left)]...)
	}
	if slot, ok := ctx.Value(checkSlotKey{}).(*checkSlot); ok {
		slot.result = &combined
	}
	return report.String(), nil
}

func (w workspace) runProjectCheck(ctx context.Context, args projectcheck.Request, dir string) (string, error) {
	argv, selection, err := args.Select(ctx, dir, w.checkSelector)
	if err != nil {
		return "", err
	}
	timeout := defaultCheckTimeout
	if args.TimeoutMS > 0 {
		timeout = min(time.Duration(args.TimeoutMS)*time.Millisecond, maxCheckTimeout)
	}
	command := strings.Join(argv, " ")
	runArgv := argv
	if args.Kind == projectcheck.KindTest {
		runArgv = projectcheck.TestCommand(argv)
	}
	if isGoTest(argv) {
		runArgv = slices.Insert(slices.Clone(argv), 2, goTestJSONFlag)
	}
	result, err := process.RunCommand(ctx, dir, runArgv, w.env, timeout, maxCaptureBytes)
	if err != nil {
		if argv[0] == projectcheck.GolangciLint && errors.Is(err, exec.ErrNotFound) {
			err = fmt.Errorf("%w; kind vet runs go vet, which finds less", err)
		}
		return "", err
	}
	checked := checkResult(dir, args.Kind, argv, &result)
	checked.Scope, checked.Focused, checked.Fallback = args.Scope, selection.Narrows() || (args.Dir != "" && dir != w.root), selection.Fallback
	for i := range checked.FailedTests {
		checked.FailedTests[i].Dir = args.Dir
	}
	note := scopeNote(checked)
	if slot, ok := ctx.Value(checkSlotKey{}).(*checkSlot); ok {
		slot.result = &checked
	}
	switch {
	case args.Kind == projectcheck.KindTest && result.Dropped, checked.Status == projectcheck.StatusPassed && !checked.Complete:
		return note + command + ": incomplete output, narrow the selection\n" + commandReport(result), nil
	case checked.Status == projectcheck.StatusEmpty:
		return note + command + ": " + NoTestsRanReport, nil
	}
	return note + checkReport(command, result), nil
}

func scopeNote(checked projectcheck.Result) string {
	var note string
	if checked.Fallback != "" {
		note = fmt.Sprintf("scope %s fell back: %s\n", checked.Scope, checked.Fallback)
	}
	if checked.Focused {
		note += "focused check: run the check without scope before you submit. Omit dir for the full workspace\n"
	}
	return note
}

func NoTestRan(stdout string) bool {
	matched := false
	for _, line := range strings.Split(stdout, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "ok") {
			continue
		}
		if !strings.Contains(trimmed, "[no tests to run]") {
			return false
		}
		matched = true
	}
	return matched
}

// checkReport keeps the lines that explain a failure: diagnostics, failing
// tests with their output, panics and FAIL summaries. ok and no-test-files
// lines are dropped.
func checkReport(command string, result process.RunResult) string {
	if result.Code == 0 && result.ContextErr == nil {
		if NoTestRan(result.Stdout) {
			return command + ": " + NoTestMatchedReport
		}
		return command + ": pass"
	}
	lines := make([]string, 0, 32)
	for _, line := range strings.Split(result.Stdout+"\n"+result.Stderr, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "ok\t") || strings.HasPrefix(trimmed, "?") || strings.HasPrefix(trimmed, "=== ") || strings.HasPrefix(trimmed, "--- PASS") || strings.HasPrefix(trimmed, "PASS") {
			continue
		}
		lines = append(lines, line)
		if len(lines) == maxCheckFailLines {
			lines = append(lines, "[more failure lines omitted]")
			break
		}
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		lines = append(lines, killedByTimeout)
	}
	return fmt.Sprintf("%s%s%d)\n%s", command, checkFailedMark, result.Code, strings.Join(lines, "\n"))
}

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
