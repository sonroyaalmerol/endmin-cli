package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/core/internal/policy"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/requests"
	"github.com/sonroyaalmerol/endmin-cli/core/internal/toolbridge"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent"
	"github.com/sonroyaalmerol/endmin-cli/internal/agent/acp"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/base/fspath"
	"github.com/sonroyaalmerol/endmin-cli/internal/edit"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/metrics"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/modelio"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/spill"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop/guard"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/hindsight"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/adapter"
	memorytool "github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/memory"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/tools/results"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
)

const (
	WaitToolName       = toolbridge.WaitToolName
	BridgeTokenEnv     = toolbridge.TokenEnv
	defaultCallBudget  = 150 * time.Second
	defaultMaxJobWaits = 8
	endedTurnCalls     = 3
	endedTurnText      = "Your handoff is saved and this stage is over. End your turn now with a short reply: nothing else runs in this stage."
)

func (h *Host) All() []string {
	return h.tools.all()
}

func (h *Host) Active() []string {
	return h.tools.enabled()
}

func (h *Host) SetActive(names []string) {
	h.tools.setEnabled(names)
	h.emit(EventToolsUpdate, h.SessionID(), map[string]any{"tools": append([]string(nil), names...)})
}

func (h *Host) toolActive(name string) bool {
	// What a stage turns off are the workflow's own tools.
	return h.tools.isEnabled(name) || h.driver.Borrows(name)
}

func (h *Host) toolKnown(name string) bool {
	return h.tools.isKnown(name)
}

func (h *Host) ActiveTools() []string {
	return workflow.SortedTools(h.tools.enabled())
}

func (h *Host) toolInstructions(toolStage int) prompt.Text {
	var offered []adapter.ToolSpec
	for _, spec := range h.describe().Tools {
		if h.offersTool(toolStage, spec.Name) {
			offered = append(offered, spec)
		}
	}
	return adapter.Instructions(offered)
}

func (h *Host) offersTool(toolStage int, name string) bool {
	if !workflow.ValidStage(toolStage) {
		return h.tools.isEnabled(name)
	}
	return slices.Contains(coding.StageTools(toolStage), name) || h.driver.Borrows(name)
}

func (h *Host) stageInfo() (int, string) {
	if marker, ok := workflow.StageMarker(h); ok {
		return marker.Stage, workflow.StageName(marker.Stage)
	}
	return -1, workflow.StageName(-1)
}

func (h *Host) inactiveTool(name string) string {
	stage, label := h.stageInfo()
	allowed := h.ActiveTools()
	reason := fmt.Sprintf("%s: %s", ErrInactiveTool.Error(), name)
	return workflow.RefusalText(reason, label, allowed, workflow.NextStep(name, stage, allowed))
}

const (
	AskUserToolName = workflow.AskUserTool
	TodoToolName    = workflow.TodoTool
)

var PassthroughToolNames = []string{AskUserToolName, toolloop.WebFetchToolName, TodoToolName, toolloop.WebSearchToolName, guidance.ReadSkillName, workflow.ReadMoreTool, workflow.ContextInspectTool, results.Search, results.Read}

type askUserArgs struct {
	Question string   `json:"question"`
	Options  []string `json:"options,omitempty"`
}

type todoItem struct {
	Title  string `json:"title"`
	Status string `json:"status"`
}

type todoArgs struct {
	Items []todoItem `json:"items"`
}

func newPassthrough(h *Host, client *toolloop.WebClient) map[string]toolloop.Tool {
	tools := make(map[string]toolloop.Tool, len(PassthroughToolNames))
	for _, tool := range client.Tools() {
		tools[tool.Name] = tool
	}
	tools[AskUserToolName] = askUserTool(h)
	tools[TodoToolName] = todoTool(h)
	tools[workflow.ReadMoreTool] = h.pages.ReadMoreTool()
	tools[workflow.ContextInspectTool] = contextInspectTool(h)
	for _, tool := range h.observations.Tools(h.resultScope) {
		tools[tool.Name] = tool
	}
	tools[guidance.ReadSkillName] = h.guide.Tool()
	return tools
}

var (
	askUserDescription        = prompt.New("core/ask_user", `Ask the operator one question and wait for the answer. With options the operator picks one or types their own answer, so give {{.AskOptionsMin}} to {{.AskOptionsMax}} short, distinct options with the recommended one first; without options the answer is free text. Ask only when a decision is genuinely the operator's to make and the request, the repository and sensible defaults do not settle it: never to ask permission to continue or to confirm a plan you can carry out. Write the question so it stands on its own.`)
	contextInspectDescription = prompt.New("core/context_inspect", `Show what this run has on record now: the objective, corrections, decisions, pending plan steps, changed files, latest checks, open findings and the tokens left. Use it when you are unsure what still holds, instead of reading the run's files again. Search earlier tool results with {{tool "history_search"}}.`)
	todoDescription           = prompt.New("core/todo", `Replace the operator-visible todo list. Each item has a title and a status of {{val "todo" "items.status" "pending"}}, {{val "todo" "items.status" "in_progress"}} or {{val "todo" "items.status" "done"}}.`)
)

var errNoWorkingContext = errors.New("no workflow stage is running in this conversation, so there is nothing on record")

func contextInspectTool(h *Host) toolloop.Tool {
	return toolloop.Tool{
		Name:        workflow.ContextInspectTool,
		Description: contextInspectDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{}}`),
		Parallel:    true,
		Run: func(ctx context.Context, _ json.RawMessage) (string, error) {
			block, err := h.driver.WorkingContext(ctx, h.steeredInStage())
			if err != nil {
				return "", err
			}
			if block == "" {
				return "", errNoWorkingContext
			}
			return block, nil
		},
	}
}

func askUserTool(h *Host) toolloop.Tool {
	return toolloop.Tool{
		Name:        AskUserToolName,
		Description: askUserDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["question"],"properties":{"question":{"type":"string"},"options":{"type":"array","items":{"type":"string"}}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var input askUserArgs
			if err := toolloop.DecodeArgs(args, &input); err != nil {
				return "", err
			}
			question := strings.TrimSpace(input.Question)
			if question == "" {
				return "", errors.New("ask_user: the question must not be empty")
			}
			if !h.HasUI() {
				return "", errors.New("ask_user: no operator UI is available; proceed on your own judgement")
			}
			if h.asksForSecrets(ctx, question) {
				return requests.SecretsInChat, nil
			}
			run, stage, budget := h.questionScope()
			if earlier, ok := h.asked.before(run, question); ok {
				return fmt.Sprintf(askedBeforeFmt, earlier), nil
			}
			if budget > 0 && h.asked.count(run, stage) >= budget {
				return fmt.Sprintf(askedEnoughFmt, budget), nil
			}
			if h.Away() {
				return h.away.LeftToModel(), nil
			}
			kind := "editor"
			var answer uiAnswer
			var ok bool
			if len(input.Options) > 0 {
				kind = "select"
				options := append([]string(nil), input.Options...)
				answer, ok = h.requestUI(ctx, kind, func(id string) uiRequest {
					return uiRequest{RequestID: id, Kind: kind, Title: question, Options: options, Other: true}
				})
			} else {
				answer, ok = h.requestUI(ctx, kind, func(id string) uiRequest {
					return uiRequest{RequestID: id, Kind: kind, Title: question, Content: ""}
				})
			}
			if ok && answer.ok {
				// What the user picks shows what they prefer; what the model
				// picked for them while they were away shows nothing of theirs.
				if !answer.byModel {
					choice := "Asked: " + question
					if len(input.Options) > 0 {
						choice += "\nThe choices: " + strings.Join(input.Options, "; ")
					}
					h.listener.Hear(choice + "\nThe user answered: " + answer.value)
				}
				h.asked.answered(run, stage, question, answer.value)
				value := answer.value
				if answer.byModel {
					value += answeredAway
				}
				if stage == workflow.StageDesign {
					return value + recordDecision, nil
				}
				return value, nil
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", errors.New("ask_user: no answer from the operator")
		},
	}
}

const (
	askedBeforeFmt = "The user answered this earlier in this run: %s\nGo on with that answer; do not ask it again."
	askedEnoughFmt = "This stage has asked the user its %d questions, all it may. Decide the rest yourself: take the option you would recommend, and record it as decided by you, with why."
	recordDecision = "\n\n(Record this under ## Decisions.)"
	answeredAway   = "\n\n(The user is away: a model chose this for them. It is no preference of theirs; do not remember it as one.)"
)

// questions are what the user was asked in each run, so that a revision or
// recovery of a stage does not ask them again.
type questions struct {
	mu      sync.Mutex
	answers map[string]map[string]string // by run and question
	asked   map[string]int               // by run and stage
}

func questionKey(question string) string {
	return strings.ToLower(basepkg.OneLine(strings.Trim(question, " ?.!")))
}

func (q *questions) before(run, question string) (string, bool) {
	if run == "" {
		return "", false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	answer, ok := q.answers[run][questionKey(question)]
	return answer, ok
}

func (q *questions) count(run string, stage int) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.asked[fmt.Sprint(run, "/", stage)]
}

func (q *questions) answered(run string, stage int, question, answer string) {
	if run == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.answers == nil {
		q.answers, q.asked = map[string]map[string]string{}, map[string]int{}
	}
	if q.answers[run] == nil {
		q.answers[run] = map[string]string{}
	}
	q.answers[run][questionKey(question)] = answer
	q.asked[fmt.Sprint(run, "/", stage)]++
}

// questionScope is the run and stage a question is asked in, and how many
// questions that stage may ask.
func (h *Host) questionScope() (run string, stage, budget int) {
	marker, ok := workflow.StageMarker(h)
	if !ok {
		return "", -1, 0
	}
	return marker.ID, marker.Stage, workflow.QuestionBudget(marker.Stage)
}

func todoTool(h *Host) toolloop.Tool {
	return toolloop.Tool{
		Name:        TodoToolName,
		Description: todoDescription.Text(),
		Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false,"required":["items"],"properties":{"items":{"type":"array","items":{"type":"object","additionalProperties":false,"required":["title","status"],"properties":{"title":{"type":"string"},"status":{"type":"string","enum":["pending","in_progress","done"]}}}}}}`),
		Run: func(ctx context.Context, args json.RawMessage) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			var input todoArgs
			if err := toolloop.DecodeArgs(args, &input); err != nil {
				return "", err
			}
			var lines []string
			for index, item := range input.Items {
				title := strings.TrimSpace(item.Title)
				if title == "" {
					return "", fmt.Errorf("todo: item %d has an empty title", index+1)
				}
				var marker string
				switch item.Status {
				case "done":
					marker = "x"
				case "in_progress":
					marker = "~"
				case "pending":
					marker = " "
				default:
					return "", fmt.Errorf("todo: item %d has an unknown status %q", index+1, item.Status)
				}
				lines = append(lines, "["+marker+"] "+title)
			}
			h.SetWidget(TodoToolName, lines)
			if len(lines) == 0 {
				return "todo list cleared", nil
			}
			return strings.Join(lines, "\n"), nil
		},
	}
}

func (a bridgeHost) CallPassthrough(ctx context.Context, name string, args json.RawMessage, decide toolbridge.DecideFunc) (mcp.Result, error) {
	host := a.h
	if host.toolKnown(name) && !host.toolActive(name) {
		return mcp.Result{IsError: true, Text: host.inactiveTool(name)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := decide(ctx, name, input)
	if block != nil && block.Block {
		return mcp.Result{IsError: true, Text: block.Reason}, nil
	}
	params := args
	if rewritten != nil {
		encoded, err := json.Marshal(rewritten)
		if err != nil {
			return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
		}
		params = encoded
	}
	tool, ok := host.passthrough[name]
	if !ok {
		return mcp.Result{IsError: true, Text: fmt.Sprintf("%s: %s", ErrUnknownTool.Error(), name)}, nil
	}
	text, images, err := tool.Call(ctx, params)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	return mcp.Result{Text: text, Images: images}, nil
}

const agentDescription = "Endmin harness agent restricted to the workflow bridge tools."

// agentBody only explains AGY's transport. The host supplies workflow rules
// to every provider, including AGY, when it opens a session.
var agentBody = prompt.New("core/agentBody", `Call exposed workflow MCP functions directly. For tools under ## Tool arguments use {{tool "call_mcp_tool"}} with the listed ServerName, bare ToolName and arguments.`)

var WorkspaceToolNames = []string{
	toolloop.ReadFileToolName,
	toolloop.ListToolName,
	toolloop.GlobFilesToolName,
	toolloop.GrepSearchToolName,
	toolloop.EditFileToolName,
	toolloop.WriteToolName,
	toolloop.RunProgramToolName,
	toolloop.BackgroundToolName,
	toolloop.GitInspectToolName,
	toolloop.ProjectCheckToolName,
	toolloop.RunScriptToolName,
	toolloop.WaitUntilToolName,
}

// eagerToolNames are the bridge tools agy loads as
// direct MCP functions. The rest stay behind call_mcp_tool. agy truncates eager
// schemas past its customization budget, so the list holds only the hot ones.
var eagerToolNames = append(slices.Clone(WorkspaceToolNames),
	coding.ToolWorkflowHandoff, memorytool.HandoffName, TodoToolName)

func workspaceCallable(name string) bool {
	return slices.Contains(WorkspaceToolNames, name)
}

// typeToolNames are the bridge tools of every workflow type, so a tool name is
// recognised whichever type a session runs.
func typeToolNames(types []adapter.Type) []string {
	var names []string
	for _, t := range types {
		names = append(names, t.Tools...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// BridgeToolNames are all the tools the bridge can serve: every workflow
// type's own tools plus the host's.
func BridgeToolNames() []string {
	return bridgeToolNames(Types())
}

func bridgeToolNames(types []adapter.Type) []string {
	names := append(typeToolNames(types), WorkspaceToolNames...)
	names = append(names, PassthroughToolNames...)
	names = append(names, WaitToolName)
	slices.Sort(names)
	return slices.Compact(names)
}

func AgentSpec() agent.AgyAgentSpec {
	return agent.AgyAgentSpec{
		Name:        agent.AgyAgentName,
		Description: agentDescription,
		Body:        agentBody.Text(),
	}
}

type workspaceSet struct {
	root  string
	tools []toolloop.Tool
	index map[string]toolloop.Tool
}

func newWorkspaceSets(log *slog.Logger, cwd, agentDir string, addDirs []string, guardMode string, outside guard.Outside, approve guard.Approval, background *toolloop.Background) []workspaceSet {
	agentRoot := fspath.ResolveLenient(agentDir)
	roots := append([]string{cwd}, fspath.NormalizeDirs(addDirs)...)
	seen := make(map[string]bool, len(roots))
	sets := make([]workspaceSet, 0, len(roots))
	for _, root := range roots {
		resolved := fspath.ResolveLenient(root)
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		if fspath.Within(agentRoot, resolved) {
			log.Debug("workflow: skipping a workspace root inside the agent directory", "root", root)
			continue
		}
		tools, err := toolloop.WorkspaceTools(resolved, toolloop.WithAgentDir(agentRoot), toolloop.WithShellGuard(guardMode), toolloop.WithOutside(outside), toolloop.WithShellApproval(approve), toolloop.WithBackground(background))
		if err != nil {
			log.Warn("workflow: workspace tools", "root", root, "error", err)
			continue
		}
		sets = append(sets, newWorkspaceSet(resolved, tools))
	}
	return sets
}

func (h *Host) cwdWorkspace() (workspaceSet, bool) {
	root := h.cwdRoot()
	for _, set := range h.workspaceSets() {
		if set.root == root {
			return set, true
		}
	}
	return workspaceSet{}, false
}

// agyRead serves a read of what agy keeps for the model under the agent
// directory, in any stage: its MCP tool schemas, which it has the model read
// before a call, and the output of this session's tool calls, which it puts
// in a file when it is long. Refusing those reads leaves the model guessing
// arguments or blind to a result. Only read tools get here, and the files
// hold only what the gate already let through.
// agyReadDirs are agy's folders for the model, resolved, for one session.
type agyReadDirs struct {
	session string
	list    [2]string
}

// agyDirs are agy's folders for the session, resolved once per session: a
// tool call checks its path against them, and resolving them walks every
// link of their path.
func (h *Host) agyDirs() *agyReadDirs {
	id := h.SessionID()
	if dirs := h.agyCache.Load(); dirs != nil && dirs.session == id {
		return dirs
	}
	dirs := &agyReadDirs{session: id}
	dirs.list[0] = fspath.ResolveLenient(agent.AgyToolSchemaDir(h.agentRoot))
	if id != "" {
		dirs.list[1] = fspath.ResolveLenient(agent.AgyStepDir(h.agentRoot, id))
	}
	h.agyCache.Store(dirs)
	return dirs
}

func (h *Host) agyRootOf(resolved string) string {
	if h.agentRoot == "" {
		return ""
	}
	root := ""
	for _, dir := range h.agyDirs().list {
		if dir != "" && fspath.Within(dir, resolved) {
			root = dir
		}
	}
	return root
}

func (h *Host) agyOwned(resolved string) bool {
	return h.agyRootOf(resolved) != ""
}

// cwdRoot is the working directory resolved, once: it does not change.
func (h *Host) cwdRoot() string {
	h.cwdOnce.Do(func() { h.cwdResolved = fspath.ResolveLenient(h.opts.Cwd) })
	return h.cwdResolved
}

func (h *Host) agyRead(name, resolved string) (workspaceSet, bool) {
	if h.agentRoot == "" || workspaceCanonical(name) != toolloop.ReadToolName {
		return workspaceSet{}, false
	}
	root := h.agyRootOf(resolved)
	if root == "" {
		return workspaceSet{}, false
	}
	tools, err := toolloop.WorkspaceTools(root)
	if err != nil {
		return workspaceSet{}, false
	}
	return newWorkspaceSet(root, tools), true
}

func newWorkspaceSet(root string, tools []toolloop.Tool) workspaceSet {
	set := workspaceSet{root: root, tools: tools, index: make(map[string]toolloop.Tool, len(tools))}
	for _, tool := range tools {
		set.index[tool.Name] = tool
	}
	return set
}

func (h *Host) runFileRead(name, root, absolute string) (workspaceSet, bool) {
	if h.driver == nil || workspaceCanonical(name) != toolloop.ReadToolName || !h.driver.ContainsVirtual(absolute) {
		return workspaceSet{}, false
	}
	mount := toolloop.WithMount(h.driver.RunFiles())
	if mount == nil {
		return workspaceSet{}, false
	}
	tools, err := toolloop.WorkspaceTools(root, toolloop.WithMounted(mount))
	if err != nil {
		return workspaceSet{}, false
	}
	return newWorkspaceSet(root, tools), true
}

func (h *Host) editingWorkspace(name string, paths []string) (workspaceSet, error) {
	base, ok := h.cwdWorkspace()
	if !ok {
		return workspaceSet{}, toolloop.ErrNoWorkspace
	}
	var others []string
	for _, path := range paths {
		set, err := h.workspaceFor(name, map[string]any{"path": path})
		if err != nil {
			return workspaceSet{}, err
		}
		if set.root != base.root {
			others = append(others, set.root)
		}
	}
	if len(others) == 0 {
		return base, nil
	}
	tools, err := toolloop.WorkspaceTools(base.root, toolloop.WithAgentDir(h.agentRoot), toolloop.WithOutside(h.outsideGate), toolloop.WithAddDirs(others))
	if err != nil {
		return workspaceSet{}, err
	}
	return newWorkspaceSet(base.root, tools), nil
}

func (h *Host) workspaceFor(name string, input map[string]any) (workspaceSet, error) {
	if paths := toolloop.InputEditPaths(input); name == toolloop.EditFileToolName && len(paths) > 0 {
		return h.editingWorkspace(name, paths)
	}
	set, ok := h.cwdWorkspace()
	if !ok {
		return workspaceSet{}, toolloop.ErrNoWorkspace
	}
	path := policy.InputPath(input)
	if canonical := workspaceCanonical(name); canonical == toolloop.RunProgramToolName || canonical == toolloop.BackgroundToolName {
		path, _ = input[cwdKey].(string)
	}
	if path == "" {
		return set, nil
	}
	target := fspath.ExpandHome(strings.TrimPrefix(path, "@"))
	if !filepath.IsAbs(target) {
		target = filepath.Join(set.root, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return workspaceSet{}, fmt.Errorf("%w: %s", toolloop.ErrPathEscape, path)
	}
	resolved, err := fspath.ResolveUnder(set.root, absolute, true)
	if err != nil {
		resolved = absolute
	}
	if agyFiles, ok := h.agyRead(name, resolved); ok {
		return agyFiles, nil
	}
	if runFiles, ok := h.runFileRead(name, set.root, absolute); ok {
		return runFiles, nil
	}
	// A text the harness saved whole, which it told the model to read.
	if spill.Readable(absolute) && slices.Contains(spillReaders, workspaceCanonical(name)) {
		return set, nil
	}
	if h.agentRoot != "" && fspath.Within(h.agentRoot, resolved) {
		return workspaceSet{}, fmt.Errorf("%w: %s; this directory is outside the workspace and cannot be read with workspace tools", ErrAgentDirPath, path)
	}
	for _, candidate := range h.workspaceSets() {
		if fspath.Within(candidate.root, resolved) {
			return candidate, nil
		}
	}
	return set, nil
}

const cwdKey = "cwd"

var workspacePathKeys = append(slices.Clip(policy.InputPathKeys), cwdKey)

var spillReaders = []string{toolloop.ReadToolName, toolloop.ReadFileToolName, toolloop.GrepSearchToolName}

func (h *Host) outsideGate(ctx context.Context, resolved string, mode guard.Access) error {
	if mode == guard.ReadAccess && h.attached.Readable(resolved) {
		return nil
	}
	if mode == guard.ReadAccess && spill.Readable(resolved) {
		return nil
	}
	return h.outside(ctx, resolved, mode)
}

// hasRelativePath says whether input has a relative path workspaceParams
// would change.
func hasRelativePath(input map[string]any) bool {
	for _, key := range workspacePathKeys {
		if value, ok := input[key].(string); ok && value != "" && !filepath.IsAbs(fspath.ExpandHome(value)) {
			return true
		}
	}
	return false
}

func workspaceParams(input map[string]any, root string) map[string]any {
	params := make(map[string]any, len(input))
	maps.Copy(params, input)
	for _, key := range workspacePathKeys {
		value, ok := params[key].(string)
		if !ok || value == "" {
			continue
		}
		value = fspath.ExpandHome(value)
		if filepath.IsAbs(value) {
			params[key] = value
			continue
		}
		params[key] = filepath.Join(root, value)
	}
	return params
}

func workspaceCanonical(name string) string {
	return policy.WorkspaceCanonical(name)
}

func (a bridgeHost) CallWorkspace(ctx context.Context, name string, args json.RawMessage, decide toolbridge.DecideFunc) (mcp.Result, error) {
	host := a.h
	if !host.toolActive(workspaceCanonical(name)) {
		return mcp.Result{IsError: true, Text: host.inactiveTool(name)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := decide(ctx, workspaceCanonical(name), input)
	if block != nil && block.Block {
		return mcp.Result{IsError: true, Text: block.Reason}, nil
	}
	if rewritten != nil {
		input = rewritten
	}
	base, ok := host.cwdWorkspace()
	if !ok {
		return mcp.Result{IsError: true, Text: toolloop.ErrNoWorkspace.Error()}, nil
	}
	set, err := host.workspaceFor(name, input)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	tool, ok := set.index[name]
	if !ok {
		return mcp.Result{IsError: true, Text: fmt.Sprintf("%s: %s", ErrUnknownTool.Error(), name)}, nil
	}
	// The arguments go to the tool as the model sent them unless they had
	// to change: rewritten by the workflow, or a relative path that has to
	// name the working directory for a tool rooted elsewhere.
	params := args
	if rewritten != nil || set.root != base.root && hasRelativePath(input) {
		if params, err = json.Marshal(workspaceParams(input, base.root)); err != nil {
			return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
		}
	}
	// Placeholders in what it writes become values again here.
	ctx, params, err = toolloop.RestoreArgs(ctx, host.toModel, set.root, name, params)
	if err != nil {
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	note := ""
	ctx = basepkg.WithProgramGetter(ctx, host.programs.Get)
	done := host.changes.WatchModel(ctx, name, params, &note)
	text, images, err := tool.Call(ctx, params)
	done()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: err.Error() + note}, nil
	}
	if note != "" && !toolloop.FailScriptRun(ctx, note) {
		text += note
	}
	return mcp.Result{Text: text, Images: images}, nil
}

func (h *Host) checkToolCollision() error {
	for _, spec := range h.describe().Tools {
		if slices.Contains(WorkspaceToolNames, spec.Name) {
			return fmt.Errorf("workflow: engine tool %q collides with a workspace tool", spec.Name)
		}
		if slices.Contains(PassthroughToolNames, spec.Name) {
			return fmt.Errorf("workflow: engine tool %q collides with a passthrough tool", spec.Name)
		}
	}
	for _, name := range WorkspaceToolNames {
		if slices.Contains(PassthroughToolNames, name) {
			return fmt.Errorf("workflow: workspace tool %q collides with a passthrough tool", name)
		}
	}
	return nil
}

func (b bridgeHost) newBridge(ctx context.Context, name string, tools mcp.Handler) (*toolbridge.Bridge, error) {
	return toolbridge.NewBridge(ctx, b, name, tools)
}

func newSessionBridge(ctx context.Context, host *Host, name string, tools mcp.Handler) (*toolbridge.Bridge, error) {
	return toolbridge.NewSessionBridge(ctx, bridgeHost{h: host}, name, tools)
}

func RunBridge(ctx context.Context, socketPath, token string, stdin io.Reader, stdout io.Writer) error {
	if ctx == nil {
		return ErrNilContext
	}
	return toolbridge.RunBridge(ctx, socketPath, token, stdin, stdout)
}

func newBridgeHandler(h *Host) *toolbridge.Handler {
	return toolbridge.NewHandler(bridgeHost{h: h})
}

func (h *Host) toolHandler() mcp.Handler {
	return toolbridge.NewGated(newBridgeHandler(h), h.toModel, h.callBudgetValue)
}

func (h *Host) fit(ctx context.Context, source string, result mcp.Result) mcp.Result {
	paged := h.profileFor(h.SessionID()) != nil
	block := h.standingReminder(h.agentSession(), func(block string) bool {
		return !paged || toolbridge.FitsFirstPart(result.Text, block)
	})
	if paged {
		result.Text = h.pages.KeepWith(result.Text, block)
		return result
	}
	if block != "" {
		block = "\n\n" + block
	}
	if limit := toolloop.MaxToolTextBytes - len(block); len(result.Text) > limit {
		callCtx, cancel := context.WithTimeout(ctx, h.callBudgetValue())
		defer cancel()
		gated := h.toModel.ToModel(callCtx, modelio.Input{ToolResult: true, Source: source, Text: result.Text})
		result.Text = spill.Clip(gated, limit)
	}
	result.Text += block
	return result
}

func (h *Host) callBudgetValue() time.Duration {
	if h.callBudget > 0 {
		return h.callBudget
	}
	return defaultCallBudget
}

func (h *Host) maxJobWaitsValue() int {
	if h.maxJobWaits > 0 {
		return h.maxJobWaits
	}
	return defaultMaxJobWaits
}

func (h *Host) cancelJobs() {
	h.jobs.CancelAll()
}

func (h *Host) pastEnd() (string, bool) {
	ended, calls := h.queue.PastEnd()
	if !ended {
		return "", false
	}
	if calls >= endedTurnCalls {
		h.spawn(h.cancelTurn)
	}
	return endedTurnText, true
}

func (h *Host) isWait(call acp.ToolCallUpdate) bool {
	if call.Name == WaitToolName || call.Title == WaitToolName {
		return true
	}
	tool, bridged := policy.BridgeCall(call, h.bridgeToolCatalog())
	return bridged && tool == WaitToolName
}

type bridgeHost struct {
	h *Host
}

func (a bridgeHost) Log() *slog.Logger { return a.h.log }

func (a bridgeHost) BridgeCommand() (string, []string, []string) {
	command := a.h.opts.BridgeCommand
	return command.Path, command.Args, command.Env
}

func (a bridgeHost) EmitBridgeReject(reason string) {
	a.h.emit(EventBridgeReject, "", map[string]any{"reason": reason})
}

func (a bridgeHost) EmitToolImages(tool string, images []llm.Image) {
	a.h.emit(EventToolImages, a.h.SessionID(), toolImages(tool, images))
}

func (a bridgeHost) Ledger() *edit.Ledger { return a.h.files.Load() }

func (a bridgeHost) Hindsight() *hindsight.Engine { return a.h.hindsightEngine() }

func (a bridgeHost) Hook(ctx context.Context, event, name string, args json.RawMessage, failed bool) error {
	return a.h.hook(ctx, event, name, args, failed)
}

func (a bridgeHost) APISession() bool { return a.h.apiSession() }

func (a bridgeHost) RecordTool(name string, args []byte, failed bool, started time.Time, resultBytes int) {
	a.h.recordTool(name, args, failed, started, resultBytes)
}

func (a bridgeHost) MemoryReminder(tool string, args json.RawMessage) string {
	return a.h.memoryReminder(a.h.agentSession(), tool, args)
}

func (h *Host) resultScope() results.Scope {
	frame := h.stack.top()
	run := frame.runID
	if frame.workflow == TypeHome {
		run = "home:" + h.SessionID()
	}
	_, stage := h.stageInfo()
	return results.Scope{Run: run, Stage: stage, Allowed: func(name string) bool { return h.toolActive(workspaceCanonical(name)) }}
}

func (a bridgeHost) ObserveResult(name string) func(string, bool) {
	scope := a.h.resultScope()
	return func(text string, failed bool) { a.h.observations.Add(scope, name, text, failed) }
}

func (a bridgeHost) Fit(ctx context.Context, source string, result mcp.Result) mcp.Result {
	return a.h.fit(ctx, source, result)
}

func (a bridgeHost) Describe() adapter.Description { return a.h.describe() }

func (a bridgeHost) DriverTools() []string { return a.h.driver.Tools() }

func (a bridgeHost) DriverBorrows(name string) bool { return a.h.driver.Borrows(name) }

func (a bridgeHost) DriverOnToolCall(ctx context.Context, name string, input map[string]any) (*workflow.Block, map[string]any) {
	return a.h.driver.OnToolCall(ctx, adapter.ToolCallEvent{ToolName: name, Input: input})
}

func (a bridgeHost) DriverExecute(ctx context.Context, name, id string, params json.RawMessage, progress func(string)) (adapter.ToolResult, error) {
	return a.h.driver.Execute(ctx, name, id, params, progress)
}

func (a bridgeHost) WorkspaceTools() []toolloop.Tool {
	set, ok := a.h.cwdWorkspace()
	if !ok {
		return nil
	}
	return set.tools
}

func (a bridgeHost) WorkspaceCallable(name string) bool { return workspaceCallable(name) }

func (a bridgeHost) PassthroughTools() map[string]toolloop.Tool { return a.h.passthrough }

func (a bridgeHost) PassthroughCallable(name string) bool {
	return slices.Contains(PassthroughToolNames, name)
}

func (a bridgeHost) ExternalToolSpecs() []mcp.Tool {
	tools := a.h.harness.Tools()
	specs := make([]mcp.Tool, 0, len(tools))
	for _, ext := range tools {
		specs = append(specs, ext.Spec)
	}
	return specs
}

func (a bridgeHost) ExternalCall(ctx context.Context, name string, args json.RawMessage) (mcp.Result, bool, error) {
	for _, ext := range a.h.harness.Tools() {
		if ext.Spec.Name == name {
			callCtx, cancel := context.WithTimeout(ctx, a.h.callBudgetValue())
			defer cancel()
			result, err := ext.Conn.CallTool(callCtx, ext.Remote, args)
			return result, true, err
		}
	}
	return mcp.Result{}, false, nil
}

func (a bridgeHost) ToolKnown(name string) bool { return a.h.toolKnown(name) }

func (a bridgeHost) ToolActive(name string) bool { return a.h.toolActive(name) }

func (a bridgeHost) InactiveTool(name string) string { return a.h.inactiveTool(name) }

func (a bridgeHost) ToolParallel(name string) bool {
	if workspaceCallable(name) {
		set, ok := a.h.cwdWorkspace()
		return ok && set.index[name].Parallel
	}
	if tool, ok := a.h.passthrough[name]; ok {
		return tool.Parallel
	}
	return a.h.driver.RunsParallel(name)
}

func (a bridgeHost) ToolReadOnly(name string) bool {
	if workspaceCallable(name) {
		set, ok := a.h.cwdWorkspace()
		return ok && set.index[name].Parallel
	}
	if tool, ok := a.h.passthrough[name]; ok {
		return tool.Parallel
	}
	return a.h.driver.ReadsOnly(name)
}

func (a bridgeHost) EagerTools() []string { return eagerToolNames }

func (a bridgeHost) BridgeToolNames() []string { return bridgeToolNames(a.h.Types()) }

func (a bridgeHost) RecordPolicyBlock(name, reason string) {
	a.h.recordEvent(metrics.EventPolicyBlock, name, reason)
}

func (a bridgeHost) Jobs() *toolbridge.JobTable { return &a.h.jobs }

func (a bridgeHost) CallBudget() time.Duration { return a.h.callBudgetValue() }

func (a bridgeHost) MaxJobWaits() int { return a.h.maxJobWaitsValue() }

func (a bridgeHost) NewID() string { return a.h.NewID() }

func (a bridgeHost) Spawn(fn func()) bool { return a.h.spawn(fn) }

func (a bridgeHost) VitalSign() { a.h.vitals.Sign() }

func (a bridgeHost) JobContext(ctx context.Context) (context.Context, context.CancelFunc, func() bool) {
	jobCtx, cancel := context.WithCancel(basepkg.WithProgramGetter(context.WithoutCancel(ctx), a.h.programs.Get))
	stop := func() bool { return false }
	if a.h.driverCtx != nil {
		stop = context.AfterFunc(a.h.driverCtx, cancel)
	}
	return jobCtx, cancel, stop
}

func (a bridgeHost) WatchModel(ctx context.Context, tool string, args json.RawMessage, note *string) func() {
	return a.h.changes.WatchModel(ctx, tool, args, note)
}

func (a bridgeHost) Gate() *modelio.Gate { return a.h.toModel }

func (a bridgeHost) Steered() <-chan struct{} { return a.h.queue.Steered() }

func (a bridgeHost) SetTerminate() { a.h.queue.SetTerminate() }

func (a bridgeHost) TakeSteering(sessionID string) []string { return a.h.takeSteering(sessionID) }

func (a bridgeHost) TakeTyped(sessionID string) []string { return a.h.takeTyped(sessionID) }

func (a bridgeHost) SessionID() string { return a.h.SessionID() }

func (a bridgeHost) FinishJob(job, tool string, result mcp.Result) {
	a.h.finishJob(job, tool, result)
}

func (a bridgeHost) TakeFinishedJob(job string) (mcp.Result, bool) { return a.h.takeFinishedJob(job) }

func (a bridgeHost) PastEnd() (string, bool) { return a.h.pastEnd() }
