package toolloop

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/process"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/codecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit/prosecheck"
	"github.com/sonroyaalmerol/endmin-cli/internal/git"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/gorun"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/localshell"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
)

const (
	ReadToolName  = "read"
	ListToolName  = guard.List
	EditToolName  = "edit"
	WriteToolName = guard.Write
	BashToolName  = "bash"

	GitInspectToolName = guard.GitInspect
	GoCheckToolName    = guard.GoCheck
	RunScriptToolName  = guard.RunScript

	defaultGitLogLimit = 20
	maxGitLogLimit     = 200
	maxCheckFailLines  = 200

	maxGrepFileBytes = 1 << 20
	maxListingLines  = 2000
	searchSkipDir    = ".git"
)

var ErrMountReadOnly = errors.New("toolloop: the workflow store is read-only for this tool; use workflow_read / workflow_ls / workflow_grep")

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
	root  string
	mount *Mount
	guard string
	env   []string
	allow func(string) bool
	// approve decides about commands of high risk; nil refuses them.
	approve guard.Approval
}

type WorkspaceOption func(*workspace)

// WithShellApproval has a person approve commands of high risk and above; a
// workspace without it refuses them.
func WithShellApproval(approve guard.Approval) WorkspaceOption {
	return func(w *workspace) {
		w.approve = approve
	}
}

func WithShellGuard(mode string) WorkspaceOption {
	return func(w *workspace) {
		w.guard = mode
	}
}

func WithOutsideAllow(allow func(string) bool) WorkspaceOption {
	return func(w *workspace) {
		w.allow = allow
	}
}

func (w workspace) outsideAllowed(resolved string) bool {
	return w.allow != nil && w.allow(resolved)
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
	target := strings.TrimSpace(arg)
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
			return key, w.mount.FS, true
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

func (w workspace) resolve(arg string, mustExist bool) (string, error) {
	target := strings.TrimSpace(arg)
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
		if !fspath.Within(w.root, resolved) && !w.outsideAllowed(resolved) {
			return "", fmt.Errorf("%w: %s; the allowed root is %s", ErrPathEscape, arg, w.root)
		}
		return resolved, nil
	}
	resolved, err := fspath.ResolveUnder(w.root, target, true)
	if err != nil {
		resolved = target
	}
	if !fspath.Within(w.root, resolved) && !w.outsideAllowed(resolved) {
		return "", fmt.Errorf("%w: %s; the allowed root is %s", ErrPathEscape, arg, w.root)
	}
	return resolved, nil
}

func (w workspace) relative(path string) string {
	relative, err := filepath.Rel(w.root, path)
	if runtime.GOOS == "windows" && (err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		if retried, retryErr := filepath.Rel(fspath.ResolveLenient(w.root), fspath.ResolveLenient(path)); retryErr == nil {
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
	writeTools.allow = nil
	localTools := w
	localTools.allow = nil
	return []Tool{
		listTool(w),
		writeTool(writeTools),
		bashTool(writeTools),
		readFileTool(w),
		globFilesTool(localTools),
		grepSearchTool(localTools),
		editFileTool(writeTools),
		gitInspectTool(localTools),
		goCheckTool(writeTools),
		goBreakCheckTool(writeTools),
		runScriptTool(writeTools),
	}
}

type listArgs struct {
	Size bool   `json:"size,omitempty"`
	Path string `json:"path,omitempty"`
}

func listTool(w workspace) Tool {
	return Tool{
		Name:        ListToolName,
		Parallel:    true,
		Description: "List a directory inside the workspace. Directories carry a trailing slash. For a single file, set size to true to get its exact byte count without reading its contents.",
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
			resolved, err := w.resolve(parsed.Path, true)
			if err != nil {
				return "", err
			}
			if parsed.Size {
				return fileSize(os.Stat(resolved))
			}
			entries, err := os.ReadDir(resolved)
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

func writeTool(w workspace) Tool {
	return Tool{
		Name:        WriteToolName,
		Description: "Write a file inside the workspace, creating parent directories. The content replaces the file.",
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
			resolved, err := w.resolve(parsed.Path, false)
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
var argOptions = jsonv2.JoinOptions(json.DefaultOptionsV1(), jsonv2.RejectUnknownMembers(true))

func DecodeArgs(args json.RawMessage, target any) error {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	if err := jsonv2.Unmarshal(trimmed, target, argOptions); err != nil {
		return fmt.Errorf("the tool arguments are not valid: %w", err)
	}
	return nil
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

const (
	SubmitToolName = "submit_output"
	submitRepairs  = 2
)

type Submission struct {
	Markdown string `json:"markdown"`
	Outcome  string `json:"outcome"`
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

func submitTool(schema spec.Schema) Tool {
	return Tool{
		Name:        SubmitToolName,
		Description: submitDescription(schema),
		Parameters:  submitParameters(schema),
	}
}

func submitDescription(schema spec.Schema) string {
	headings := "no headings are required"
	if len(schema.Headings) > 0 {
		headings = "the markdown must hold a non-empty `## " + strings.Join(schema.Headings, "`, `## ") + "` section"
	}
	return fmt.Sprintf(
		"Finish the stage by submitting its output. The output is saved only when the %s schema accepts it; %s and the outcome must be one of: %s.",
		schema.Name, headings, strings.Join(schema.OutcomeEnum(), ", "),
	)
}

func submitParameters(schema spec.Schema) json.RawMessage {
	enum, err := json.Marshal(schema.OutcomeEnum())
	if err != nil {
		enum = []byte("[]")
	}
	return json.RawMessage(fmt.Sprintf(
		`{"type":"object","additionalProperties":false,"required":["markdown","outcome"],"properties":{"markdown":{"type":"string"},"outcome":{"type":"string","enum":%s}}}`,
		enum,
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
	defaultBashTimeout = 2 * time.Minute
	maxBashTimeout     = 10 * time.Minute
)

type bashArgs struct {
	Measure   bool   `json:"measure,omitempty"`
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeoutMs,omitempty"`
}

func bashTool(w workspace) Tool {
	return Tool{
		Name:        BashToolName,
		Description: "Run a command in the workspace root. Set measure to true for one wall-clock sample including process startup. Use project benchmarks for per-operation costs. The whole process group is killed on timeout or cancellation, and the output is truncated to 64 KiB. The workflow store mount is not visible to bash. Use it only for what no dedicated tool expresses: inspect git with git_inspect, run Go build, vet and test with go_check, use run_script for one-off inline data processing, and read, search and edit files with read_file, glob_files, grep_search and edit_file. The shell guard warns about or refuses shell work a tool covers.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{"command":{"type":"string"},"measure":{"type":"boolean"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed bashArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if strings.TrimSpace(parsed.Command) == "" {
				return "", errors.New("the command is empty")
			}
			cmd := localshell.Resolve(parsed.Command)
			if err := guard.Allow(ctx, w.root, cmd.Dialect, parsed.Command, w.approve); err != nil {
				return "", err
			}
			notices, deny := guard.Check(w.guard, parsed.Command)
			if deny {
				return "", errors.New(strings.Join(notices, "\n"))
			}
			output, err := w.bash(ctx, cmd.Args, parsed)
			if err != nil {
				return "", err
			}
			if len(notices) > 0 {
				return ClipToolText(strings.Join(notices, "\n") + "\n" + output), nil
			}
			return output, nil
		},
	}
}

type runScriptArgs struct {
	Code      string   `json:"code"`
	Args      []string `json:"args,omitempty"`
	Stdin     string   `json:"stdin,omitempty"`
	Write     bool     `json:"write,omitempty"`
	TimeoutMS int      `json:"timeoutMs"`
}

func runScriptTool(w workspace) Tool {
	return Tool{
		Name:        RunScriptToolName,
		Description: "Process data or transform files with a one-off inline script, such as parsing JSON, filtering records or computing statistics. Use Go syntax with package main and func main() in the embedded Yaegi interpreter, regardless of project language. No Go installation is required. The whole process group is killed on timeout or cancellation, and the output is truncated. The script is read-only unless write is true; args is passed as os.Args[1:] and stdin as os.Stdin. Use the project runner for existing scripts, tests and builds.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["code"],"properties":{"code":{"type":"string"},"args":{"type":"array","items":{"type":"string"}},"stdin":{"type":"string"},"write":{"type":"boolean","default":false},"timeoutMs":{"type":"integer","minimum":1}}}`),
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
			timeout := defaultBashTimeout
			if parsed.TimeoutMS > 0 {
				timeout = min(time.Duration(parsed.TimeoutMS)*time.Millisecond, maxBashTimeout)
			}
			req := gorun.Request{Code: parsed.Code, Args: parsed.Args, Stdin: parsed.Stdin, ReadOnly: !parsed.Write}
			result, err := gorun.Exec(ctx, w.root, w.env, req, timeout, maxToolTextBytes)
			if err != nil {
				return "", err
			}
			return bashReport(result), nil
		},
	}
}

func (w workspace) bash(ctx context.Context, argv []string, args bashArgs) (string, error) {
	timeout := defaultBashTimeout
	if args.TimeoutMS > 0 {
		timeout = time.Duration(args.TimeoutMS) * time.Millisecond
	}
	timeout = min(timeout, maxBashTimeout)
	var start time.Time
	if args.Measure {
		start = time.Now()
	}
	result, err := process.RunCommand(ctx, w.root, argv, w.env, timeout, maxToolTextBytes)
	if err != nil {
		return "", err
	}
	if args.Measure {
		return "wall time (including startup): " + time.Since(start).String() + "\n" + bashReport(result), nil
	}
	return bashReport(result), nil
}

func bashReport(result process.RunResult) string {
	parts := make([]string, 0, 4)
	if out := strings.TrimRight(result.Stdout, "\n"); out != "" {
		parts = append(parts, out)
	}
	if errOut := strings.TrimRight(result.Stderr, "\n"); errOut != "" {
		parts = append(parts, "stderr:\n"+errOut)
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		parts = append(parts, "command killed: timeout")
	} else if result.ContextErr != nil {
		parts = append(parts, "command killed: "+result.ContextErr.Error())
	}
	if result.Dropped {
		parts = append(parts, "[output truncated at 64 KiB]")
	}
	parts = append(parts, fmt.Sprintf("exit code: %d", result.Code))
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

// gitInspectTool answers the read-only git questions workers otherwise ask
// through bash: status, diff, log and show, through git, which never runs a
// shell or a program the repository configures.
func gitInspectTool(w workspace) Tool {
	return Tool{
		ToolSpec: llm.ToolSpec{
			Name:        GitInspectToolName,
			Description: "Inspect the repository with git, read-only. status: short status with branch. diff: working tree changes (staged for the index, ref to compare against a commit, stat for a summary). log: one line per commit, newest first (limit, default 20). show: one commit (ref, default HEAD), as a stat summary unless paths narrow it. paths restricts any action to those files or directories.",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["action"],"properties":{"action":{"type":"string","enum":["status","diff","log","show"]},"ref":{"type":"string"},"paths":{"type":"array","items":{"type":"string"}},"staged":{"type":"boolean"},"stat":{"type":"boolean"},"limit":{"type":"integer","minimum":1}}}`),
		},
		Parallel: true,
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args gitInspectArgs
			if err := DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			out, err := gitInspect(ctx, git.Open(w.root, git.WithEnv(w.env)), args)
			if err != nil {
				return "", err
			}
			out = strings.TrimRight(out, "\n")
			if out == "" {
				return "(no output)", nil
			}
			return ClipToolText(out), nil
		},
	}
}

func gitInspect(ctx context.Context, g *git.Git, args gitInspectArgs) (string, error) {
	ref := strings.TrimSpace(args.Ref)
	if strings.HasPrefix(ref, "-") {
		return "", errors.New("ref must name a commit, not an option")
	}
	switch args.Action {
	case "status":
		branch, err := g.Branch(ctx)
		if err != nil {
			branch = "HEAD (no commits yet)"
		}
		entries, err := g.Status(ctx, args.Paths...)
		return git.StatusText(branch, entries), err
	case "diff":
		opts := git.DiffOptions{From: ref, Cached: args.Staged, Paths: args.Paths}
		if args.Stat {
			stats, err := g.DiffStat(ctx, opts)
			return git.StatText(stats), err
		}
		return g.Diff(ctx, opts)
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
		return g.Show(ctx, cmp.Or(ref, "HEAD"), args.Stat || len(args.Paths) == 0, args.Paths...)
	}
	return "", fmt.Errorf("unknown action %q: use status, diff, log or show", args.Action)
}

type goCheckArgs struct {
	Kind      string   `json:"kind"`
	Packages  []string `json:"packages,omitempty"`
	Run       string   `json:"run,omitempty"`
	Race      bool     `json:"race,omitempty"`
	TimeoutMS int      `json:"timeoutMs,omitempty"`
	// Action stands in for kind: git_inspect names its mode action, and
	// models carry that name over.
	Action string `json:"action,omitempty"`
}

// goCheckTool runs go build, vet or test and reports only what failed, so a
// passing check costs one line instead of the whole compiler or test output.
func goCheckTool(w workspace) Tool {
	last := &checkMemo{}
	return Tool{
		ToolSpec: llm.ToolSpec{
			Name:        GoCheckToolName,
			Description: "Run a Go check in the workspace root: build, vet, test, or fmt (gofmt, read-only: lists unformatted files with their diff). packages defaults to ./...; run is a go test -run pattern; race adds the race detector to build or test. Reports a one-line pass, a warning when run matched no test, or only the failing lines (compiler and vet diagnostics, failing tests and their output, panics).",
			Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["kind"],"properties":{"kind":{"type":"string","enum":["build","vet","test","fmt"]},"packages":{"type":"array","items":{"type":"string"}},"run":{"type":"string"},"race":{"type":"boolean"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		},
		Run: func(ctx context.Context, raw json.RawMessage) (string, error) {
			var args goCheckArgs
			if err := DecodeArgs(raw, &args); err != nil {
				return "", err
			}
			argv, err := goCheckArgv(args)
			if err != nil {
				return "", err
			}
			timeout := defaultBashTimeout
			if args.TimeoutMS > 0 {
				timeout = min(time.Duration(args.TimeoutMS)*time.Millisecond, maxBashTimeout)
			}
			command := strings.Join(argv, " ")
			print := ""
			if args.Kind != "test" {
				print = goSourcePrint(w.root)
				if report, ok := last.same(command, print); ok {
					return report + goCheckSame, nil
				}
			}
			result, err := process.RunCommand(ctx, w.root, argv, w.env, timeout, maxToolTextBytes)
			if err != nil {
				return "", err
			}
			report := goCheckReport(command, result)
			if print != "" {
				last.keep(command, print, report)
			}
			return report, nil
		},
	}
}

// goCheckSame follows a report that a check gave before on the same sources.
const goCheckSame = "\n(No Go source changed since this check last ran, so this is its result from then. Change something before running it again.)"

// checkMemo keeps the last report of each check with the sources it ran on.
type checkMemo struct {
	mu      sync.Mutex
	reports map[string][2]string
}

func (m *checkMemo) same(command, print string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept, ok := m.reports[command]
	return kept[1], ok && kept[0] == print
}

func (m *checkMemo) keep(command, print, report string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reports == nil {
		m.reports = map[string][2]string{}
	}
	m.reports[command] = [2]string{print, report}
}

var printSeed = maphash.MakeSeed()

// goSourcePrint stands for the Go sources under root by their names, sizes and
// times, or is empty when they cannot be read.
func goSourcePrint(root string) string {
	var sum uint64
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(name) {
		case ".go", ".mod", ".sum", ".work", ".s", ".c", ".h":
		default:
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		sum = (sum*1099511628211 ^ maphash.String(printSeed, path)) + uint64(info.Size())*31 + uint64(info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		return ""
	}
	return strconv.FormatUint(sum, 16)
}

func goCheckArgv(args goCheckArgs) ([]string, error) {
	if args.Kind == "" {
		args.Kind = args.Action
	}
	packages := args.Packages
	if len(packages) == 0 {
		packages = []string{"./..."}
	}
	for _, pkg := range packages {
		if strings.HasPrefix(strings.TrimSpace(pkg), "-") {
			return nil, errors.New("packages must be import paths or patterns, not flags")
		}
	}
	var argv []string
	switch args.Kind {
	case "build", "vet":
		argv = []string{"go", args.Kind}
	case "test":
		argv = []string{"go", "test", "-count=1"}
		if run := strings.TrimSpace(args.Run); run != "" {
			argv = append(argv, "-run", run)
		}
	case "fmt":
		if args.Race {
			return nil, errors.New("race applies to build and test; gofmt has no race detector")
		}
		// gofmt takes directories and walks them, so a ./... pattern names
		// the directory it starts from.
		argv = []string{"gofmt", "-l", "-d"}
		for _, pkg := range packages {
			dir := strings.TrimSuffix(strings.TrimSpace(pkg), "/...")
			if dir == "" {
				dir = "."
			}
			argv = append(argv, dir)
		}
		return argv, nil
	default:
		return nil, fmt.Errorf("unknown kind %q: use build, vet, test or fmt", args.Kind)
	}
	if args.Race {
		if args.Kind == "vet" {
			return nil, errors.New("race applies to build and test; go vet has no race detector")
		}
		argv = append(argv, "-race")
	}
	return append(argv, packages...), nil
}

// noTestRan reports whether go test ran no test in any package: each ok line
// carries [no tests to run], which a -run pattern that matches nothing gives.
func noTestRan(stdout string) bool {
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

// goCheckReport keeps the lines that explain a failure: diagnostics, failing
// tests with their output, panics and FAIL summaries. ok and no-test-files
// lines are dropped.
func goCheckReport(command string, result process.RunResult) string {
	if result.Code == 0 && result.ContextErr == nil {
		if noTestRan(result.Stdout) {
			return command + ": pass, but no test matched: check the run pattern"
		}
		return command + ": pass"
	}
	lines := make([]string, 0, 32)
	for _, line := range strings.Split(result.Stdout+"\n"+result.Stderr, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "ok ") || strings.HasPrefix(trimmed, "ok\t") || strings.HasPrefix(trimmed, "?") || strings.HasPrefix(trimmed, "=== RUN") || strings.HasPrefix(trimmed, "--- PASS") || strings.HasPrefix(trimmed, "PASS") {
			continue
		}
		lines = append(lines, line)
		if len(lines) == maxCheckFailLines {
			lines = append(lines, "[more failure lines omitted]")
			break
		}
	}
	if errors.Is(result.ContextErr, context.DeadlineExceeded) {
		lines = append(lines, "command killed: timeout")
	}
	return fmt.Sprintf("%s: fail (exit %d)\n%s", command, result.Code, strings.Join(lines, "\n"))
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
