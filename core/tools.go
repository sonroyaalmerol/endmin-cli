package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/spec/prompt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/sonroyaalmerol/endmin-cli/agent"
	basepkg "github.com/sonroyaalmerol/endmin-cli/internal/base"
	"github.com/sonroyaalmerol/endmin-cli/internal/guidance"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
	"github.com/sonroyaalmerol/endmin-cli/internal/llm/toolloop"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow"
	"github.com/sonroyaalmerol/endmin-cli/internal/workflow/types/coding"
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
	return h.tools.isEnabled(name) || h.driver.borrows(name)
}

func (h *Host) toolKnown(name string) bool {
	return h.tools.isKnown(name)
}

func (h *Host) ActiveTools() []string {
	return workflow.SortedTools(h.tools.enabled())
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

var PassthroughToolNames = []string{AskUserToolName, toolloop.WebFetchToolName, TodoToolName, toolloop.WebSearchToolName, guidance.ReadSkillName, workflow.ReadMoreTool}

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
	tools[workflow.ReadMoreTool] = readMoreTool(h)
	tools[guidance.ReadSkillName] = h.guide.Tool()
	return tools
}

func askUserTool(h *Host) toolloop.Tool {
	return toolloop.Tool{
		Name:        AskUserToolName,
		Description: "Ask the operator one question and wait for the answer. With options the operator picks one or types their own answer, so give 2 to 6 short, distinct options with the recommended one first; without options the answer is free text. Ask only when a decision is genuinely the operator's to make and the request, the repository and sensible defaults do not settle it: never to ask permission to continue or to confirm a plan you can carry out. Write the question so it stands on its own.",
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
				return secretsInChat, nil
			}
			run, stage, budget := h.questionScope()
			if earlier, ok := h.asked.before(run, question); ok {
				return fmt.Sprintf(askedBeforeFmt, earlier), nil
			}
			if budget > 0 && h.asked.count(run, stage) >= budget {
				return fmt.Sprintf(askedEnoughFmt, budget), nil
			}
			if h.Away() {
				return h.leftToModel(), nil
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
					h.listener.hear(choice + "\nThe user answered: " + answer.value)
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
		Description: "Replace the operator-visible todo list. Each item has a title and a status of pending, in_progress or done.",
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

func (b *bridgeHandler) callPassthrough(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error) {
	host := b.host
	if host.toolKnown(name) && !host.toolActive(name) {
		return mcp.Result{IsError: true, Text: host.inactiveTool(name)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := b.decide(ctx, name, input)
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

// agentBody is the system prompt of the agent agy runs a workflow session as.
var agentBody = prompt.New("core/agentBody", "The Endmin harness drives this session. Only the `workflow` MCP server tools exist. "+
	"The workspace tools below and {{eagerTools}} are functions of their own, named `{{lit \"mcp_workflow_<tool>\"}}`; call every other one via {{tool \"call_mcp_tool\"}} with `ServerName: \"workflow\"`, the bare `ToolName` and the parameter names listed under `## Tool arguments`. "+
	"Workspace tools: {{workspaceTools}} operate inside the workspace. "+
	"Always use the dedicated tool over bash: {{tool \"read_file\"}} over cat, head, tail and sed -n; {{tool \"glob_files\"}} over find and ls -R; {{tool \"grep_search\"}} over grep and rg; {{tool \"edit_file\"}} over sed -i and python rewrites; {{tool \"git_inspect\"}} over git status, diff, log and show; {{tool \"go_check\"}} over go build, vet, test and gofmt -l. "+
	"Read stage handoffs with {{tool \"workflow_handoff_read\"}} by stage name instead of building run paths. "+
	"Keep bash for what no tool expresses (formatters, other toolchains, flags the tools lack) and never chain commands with echo separators; issue separate tool calls in one turn instead. "+
	"Calls that only read run at the same time when you send them in one turn, so send every read you already know you need together, not one per turn. "+
	"The shell guard flags shell work a tool covers, including inside bash -c, eval and xargs. "+
	"Passthrough tools: {{tool \"web_search\"}} and {{tool \"fetch_content\"}} reach the web, {{tool \"ask_user\"}} asks the operator, and {{tool \"todo\"}} tracks the visible step list. "+
	"The remaining tools drive the workflow. Map native names to the bridge: {{agyBridge}}. "+
	"Subagents, scheduling, messaging, workflows and image generation are unavailable, and so are the other native tools.")

var WorkspaceToolNames = []string{
	toolloop.ReadFileToolName,
	toolloop.ListToolName,
	toolloop.GlobFilesToolName,
	toolloop.GrepSearchToolName,
	toolloop.EditFileToolName,
	toolloop.WriteToolName,
	toolloop.BashToolName,
	toolloop.GitInspectToolName,
	toolloop.GoCheckToolName,
}

// eagerToolNames are the bridge tools agy loads as functions of their own, as
// mcp_workflow_<tool>; the rest stay behind call_mcp_tool. agy truncates eager
// schemas past its customization budget, so the list holds only the hot ones.
var eagerToolNames = append(slices.Clone(WorkspaceToolNames),
	coding.ToolWorkflowHandoff, coding.ToolWorkflowHandoffRead, coding.ToolWorkflowRead, TodoToolName)

func workspaceCallable(name string) bool {
	return slices.Contains(WorkspaceToolNames, name)
}

// typeToolNames are the bridge tools of every workflow type, so a tool name is
// recognised whichever type a session runs.
func typeToolNames() []string {
	var names []string
	for _, t := range Types() {
		names = append(names, t.Tools...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// BridgeToolNames are all the tools the bridge can serve: every workflow
// type's own tools plus the host's.
func BridgeToolNames() []string {
	names := append(typeToolNames(), WorkspaceToolNames...)
	names = append(names, PassthroughToolNames...)
	names = append(names, WaitToolName)
	slices.Sort(names)
	return slices.Compact(names)
}

func AgentSpec() agent.AgyAgentSpec {
	return agent.AgyAgentSpec{
		Name:        agent.AgyAgentName,
		Description: agentDescription,
		Server:      BridgeServerURL,
		Tools:       BridgeToolNames(),
		Body:        agentBody.Text(),
	}
}

type workspaceSet struct {
	root  string
	tools []toolloop.Tool
	index map[string]toolloop.Tool
}

func newWorkspaceSets(log *slog.Logger, cwd, agentDir string, addDirs []string, guard string, allow func(string) bool, approve toolloop.ShellApproval) []workspaceSet {
	agentRoot := basepkg.ResolveLenient(agentDir)
	roots := append([]string{cwd}, basepkg.NormalizeDirs(addDirs)...)
	seen := make(map[string]bool, len(roots))
	sets := make([]workspaceSet, 0, len(roots))
	for _, root := range roots {
		resolved := basepkg.ResolveLenient(root)
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		if basepkg.Within(agentRoot, resolved) {
			log.Debug("workflow: skipping a workspace root inside the agent directory", "root", root)
			continue
		}
		tools, err := toolloop.WorkspaceTools(resolved, toolloop.WithShellGuard(guard), toolloop.WithOutsideAllow(allow), toolloop.WithShellApproval(approve))
		if err != nil {
			log.Warn("workflow: workspace tools", "root", root, "error", err)
			continue
		}
		set := workspaceSet{root: resolved, tools: tools, index: make(map[string]toolloop.Tool, len(tools))}
		for _, tool := range tools {
			set.index[tool.Name] = tool
		}
		sets = append(sets, set)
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
	dirs.list[0] = basepkg.ResolveLenient(agent.AgyToolSchemaDir(h.agentRoot))
	if id != "" {
		dirs.list[1] = basepkg.ResolveLenient(agent.AgyStepDir(h.agentRoot, id))
	}
	h.agyCache.Store(dirs)
	return dirs
}

// cwdRoot is the working directory resolved, once: it does not change.
func (h *Host) cwdRoot() string {
	h.cwdOnce.Do(func() { h.cwdResolved = basepkg.ResolveLenient(h.opts.Cwd) })
	return h.cwdResolved
}

func (h *Host) agyRead(name, resolved string) (workspaceSet, bool) {
	if h.agentRoot == "" || workspaceCanonical(name) != toolloop.ReadToolName {
		return workspaceSet{}, false
	}
	dirs := h.agyDirs()
	root := ""
	for _, dir := range dirs.list {
		if dir != "" && basepkg.Within(dir, resolved) {
			root = dir
		}
	}
	if root == "" {
		return workspaceSet{}, false
	}
	tools, err := toolloop.WorkspaceTools(root)
	if err != nil {
		return workspaceSet{}, false
	}
	set := workspaceSet{root: root, tools: tools, index: make(map[string]toolloop.Tool, len(tools))}
	for _, tool := range tools {
		set.index[tool.Name] = tool
	}
	return set, true
}

func (h *Host) workspaceFor(name string, input map[string]any) (workspaceSet, error) {
	set, ok := h.cwdWorkspace()
	if !ok {
		return workspaceSet{}, toolloop.ErrNoWorkspace
	}
	path := inputPath(input)
	if path == "" {
		return set, nil
	}
	target := path
	if !filepath.IsAbs(target) {
		target = filepath.Join(set.root, target)
	}
	absolute, err := filepath.Abs(target)
	if err != nil {
		return workspaceSet{}, fmt.Errorf("%w: %s", toolloop.ErrPathEscape, path)
	}
	resolved, err := basepkg.ResolveUnder(set.root, absolute, true)
	if err != nil {
		resolved = absolute
	}
	if agyFiles, ok := h.agyRead(name, resolved); ok {
		return agyFiles, nil
	}
	if h.agentRoot != "" && basepkg.Within(h.agentRoot, resolved) {
		return workspaceSet{}, fmt.Errorf("%w: %s; use workflow_read", ErrAgentDirPath, path)
	}
	for _, candidate := range h.workspaceSets() {
		if basepkg.Within(candidate.root, resolved) {
			return candidate, nil
		}
	}
	if h.outsideAllowed(name, resolved) {
		return set, nil
	}
	stage, label := h.stageInfo()
	allowed := h.ActiveTools()
	reason := fmt.Sprintf("%s: %s", toolloop.ErrPathEscape.Error(), path)
	next := workflow.NextStep(name, stage, allowed)
	return workspaceSet{}, workflow.Guidance(toolloop.ErrPathEscape, label, reason, allowed, next)
}

var outsideReadTools = []string{toolloop.ReadToolName, toolloop.ReadFileToolName, toolloop.ListToolName}

func (h *Host) outsideAllowed(name, resolved string) bool {
	if !slices.Contains(outsideReadTools, name) {
		return false
	}
	return h.outsideReadable(resolved)
}

func (h *Host) outsideReadable(resolved string) bool {
	// What the user attached is there to be read, in any stage.
	if h.attached.readable(resolved) {
		return true
	}
	// Before a run the model may look around, as in Research; later stages
	// work from what Research found.
	if stage, _ := h.stageInfo(); stage > workflow.StageResearch {
		return false
	}
	if h.agentRoot != "" && basepkg.Within(h.agentRoot, resolved) {
		return false
	}
	for _, set := range h.workspaceSets() {
		if basepkg.Within(set.root, resolved) {
			return false
		}
	}
	return basepkg.OutsideReadable(resolved)
}

// hasRelativePath says whether input has a relative path workspaceParams
// would change.
func hasRelativePath(input map[string]any) bool {
	for _, key := range inputPathKeys {
		if value, ok := input[key].(string); ok && value != "" && !filepath.IsAbs(value) {
			return true
		}
	}
	return false
}

func workspaceParams(input map[string]any, root string) map[string]any {
	params := make(map[string]any, len(input))
	maps.Copy(params, input)
	for _, key := range inputPathKeys {
		value, ok := params[key].(string)
		if !ok || value == "" || filepath.IsAbs(value) {
			continue
		}
		params[key] = filepath.Join(root, value)
	}
	return params
}

func workspaceCanonical(name string) string {
	switch name {
	case toolloop.ListToolName, toolloop.ReadFileToolName, toolloop.GlobFilesToolName, toolloop.GrepSearchToolName:
		return toolloop.ReadToolName
	case toolloop.EditFileToolName:
		return toolloop.EditToolName
	}
	return name
}

func (b *bridgeHandler) callWorkspace(ctx context.Context, name string, args json.RawMessage) (mcp.Result, error) {
	host := b.host
	if !host.toolActive(workspaceCanonical(name)) {
		return mcp.Result{IsError: true, Text: host.inactiveTool(name)}, nil
	}
	input, err := decodeInput(args)
	if err != nil {
		return mcp.Result{IsError: true, Text: "invalid arguments: " + err.Error()}, nil
	}
	block, rewritten := b.decide(ctx, workspaceCanonical(name), input)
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
	params, err = toolloop.RestoreArgs(host.toModel, set.root, name, params)
	if err != nil {
		return mcp.Result{IsError: true, Text: err.Error()}, nil
	}
	note := ""
	done := host.watchModel(ctx, name, params, &note)
	text, images, err := tool.Call(ctx, params)
	done()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return mcp.Result{}, ctxErr
		}
		return mcp.Result{IsError: true, Text: err.Error() + note}, nil
	}
	text += note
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
