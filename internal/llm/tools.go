package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	ReadToolName  = "read"
	ListToolName  = "ls"
	EditToolName  = "edit"
	WriteToolName = "write"
	BashToolName  = "bash"

	maxGrepFileBytes = 1 << 20
	maxListingLines  = 2000
	searchSkipDir    = ".git"
)

var ErrMountReadOnly = errors.New("llm: the workflow store is read-only for this tool; use workflow_read / workflow_ls / workflow_grep")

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
}

type WorkspaceOption func(*workspace)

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
	abs, err := base.Cwd(dir)
	if err != nil {
		return workspace{}, fmt.Errorf("llm: resolve the workspace: %w", err)
	}
	resolved, err := base.ResolveExisting(abs)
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
		resolved, err := base.ResolveExisting(target)
		if err != nil {
			return "", err
		}
		if !base.Within(w.root, resolved) && !w.outsideAllowed(resolved) {
			return "", fmt.Errorf("%w: %s; the allowed root is %s", ErrPathEscape, arg, w.root)
		}
		return resolved, nil
	}
	resolved := base.ResolveLenient(target)
	if !base.Within(w.root, resolved) && !w.outsideAllowed(resolved) {
		return "", fmt.Errorf("%w: %s; the allowed root is %s", ErrPathEscape, arg, w.root)
	}
	return resolved, nil
}

func (w workspace) relative(path string) string {
	relative, err := filepath.Rel(w.root, path)
	if runtime.GOOS == "windows" && (err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		if retried, retryErr := filepath.Rel(base.ResolveLenient(w.root), base.ResolveLenient(path)); retryErr == nil {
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
	}
}

type listArgs struct {
	Path string `json:"path,omitempty"`
}

func listTool(w workspace) Tool {
	return Tool{
		Name:        ListToolName,
		Description: "List a directory inside the workspace. Directories carry a trailing slash.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var parsed listArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if key, fsys, ok := w.mountKey(parsed.Path); ok {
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
			if err := os.MkdirAll(filepath.Dir(resolved), 0o755); err != nil {
				return "", err
			}
			if err := os.WriteFile(resolved, []byte(parsed.Content), 0o644); err != nil {
				return "", err
			}
			return fmt.Sprintf("wrote %s (%d bytes)", parsed.Path, len(parsed.Content)), nil
		},
	}
}

func DecodeArgs(args json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(args))
	if trimmed == "" {
		trimmed = "{}"
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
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
	Command   string `json:"command"`
	TimeoutMS int    `json:"timeoutMs,omitempty"`
}

func bashTool(w workspace) Tool {
	return Tool{
		Name:        BashToolName,
		Description: "Run a bash command in the workspace root. The whole process group is killed on timeout or cancellation, and the output is truncated to 64 KiB. The workflow store mount is not visible to bash. Use it for builds, tests, formatters and git; read, search and edit files with read_file, glob_files, grep_search and edit_file, because the shell guard warns about or refuses shell file work.",
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["command"],"properties":{"command":{"type":"string"},"timeoutMs":{"type":"integer","minimum":1}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			var parsed bashArgs
			if err := DecodeArgs(args, &parsed); err != nil {
				return "", err
			}
			if strings.TrimSpace(parsed.Command) == "" {
				return "", errors.New("the command is empty")
			}
			notices, deny := ShellGuardCheck(w.guard, parsed.Command)
			if deny {
				return "", errors.New(strings.Join(notices, "\n"))
			}
			output, err := w.bash(ctx, parsed)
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

func (w workspace) bash(ctx context.Context, args bashArgs) (string, error) {
	timeout := defaultBashTimeout
	if args.TimeoutMS > 0 {
		timeout = time.Duration(args.TimeoutMS) * time.Millisecond
	}
	timeout = min(timeout, maxBashTimeout)
	result, err := base.RunCommand(ctx, w.root, shellCommand(args.Command), w.env, timeout, maxToolTextBytes)
	if err != nil {
		return "", err
	}
	return bashReport(result), nil
}

func bashReport(result base.RunResult) string {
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

const (
	judgeMaxTokens   = 300
	judgeTaskChars   = 2000
	judgeOutputChars = 6000
	judgeRetention   = "short"

	contractChars = 2000
	summaryChars  = 12000

	promptTailChars = 300
	promptEllipsis  = "\n...\n"
)

const ScopeSystemPrompt = `You judge whether the saved output of one stage of a staged engineering workflow conforms to the stage contract and fits the task. Do not rewrite the output.
The stage contract names what the stage must produce; the recorded outcome says how the stage ended.
Reply with exactly one verdict from this closed set:
accept: the output conforms to the stage contract and fits the task; the stage's recorded outcome decides what happens next.
revise: the output does not conform to the stage contract or does not fit the task; the same stage must be redone and the reason states what to fix.
recover: the premise is wrong, so the work must restart from research; the reason states why.
halt: the work cannot continue; the reason states the blocker.
Reply JSON only: {"verdict":"accept|revise|recover|halt","reason":"<at most 280 characters>"}`

const ScopeTurnSystemPrompt = `You judge whether the agent of one stage of a staged engineering workflow is still working inside its stage contract. The contract names the work this stage allows and the artifact it saves; the activity summary lists the agent's recent tool calls.
Drift is work that belongs to another stage: Research, Design or Plan editing project source files, or Execute redesigning or replanning instead of carrying out the plan. Reading, searching, listing and read-only checks are never drift.
Reply JSON only: {"inScope":true|false,"reason":"<at most 280 characters>"}. Use inScope false only for drift, and then the reason names the work the agent left.`

const verdictSchema = `{"type":"object","additionalProperties":false,"required":["verdict","reason"],"properties":{"verdict":{"type":"string","enum":["accept","revise","recover","halt"]},"reason":{"type":"string","minLength":1,"maxLength":280}}}`

const turnSchema = `{"type":"object","additionalProperties":false,"required":["inScope","reason"],"properties":{"inScope":{"type":"boolean"},"reason":{"type":"string","minLength":1,"maxLength":280}}}`

func content(task string, o spec.StageOutput) string {
	parts := []string{
		"Task:\n" + ScopeTruncatePrompt(strings.TrimSpace(task), judgeTaskChars),
		"Stage: " + string(o.Stage),
		"Recorded outcome: " + string(o.Outcome),
		"Output:\n" + ScopeTruncatePrompt(o.Markdown, judgeOutputChars),
	}
	return strings.Join(parts, "\n\n")
}

func turnContent(stage, contract, summary string) string {
	parts := []string{
		"Stage: " + stage,
		"Stage contract:\n" + ScopeTruncatePrompt(strings.TrimSpace(contract), contractChars),
		"Recent agent tool calls:\n" + ScopeTruncatePrompt(strings.TrimSpace(summary), summaryChars),
	}
	return strings.Join(parts, "\n\n")
}

func ScopeTruncatePrompt(prompt string, maxChars int) string {
	runes := []rune(prompt)
	if maxChars <= 0 || len(runes) <= maxChars {
		return prompt
	}
	ellipsis := []rune(promptEllipsis)
	if maxChars <= promptTailChars+len(ellipsis) {
		return string(runes[:maxChars])
	}
	head := maxChars - promptTailChars - len(ellipsis)
	return string(runes[:head]) + promptEllipsis + string(runes[len(runes)-promptTailChars:])
}
