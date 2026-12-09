# Ground truth: snry-ai-logic (MWP Go core)

Read-only survey of `/home/rex/snry-ai-logic` (module `github.com/sonroyaalmerol/snry-ai-logic`)
on 2026-12-09. No changes were made to that repository during this pass.

## 1. Toolchain and baseline

```
$ go version
go version go1.27.5 linux/amd64
$ go env GOVERSION GOTOOLCHAIN
go1.27.5
auto
$ head -5 go.mod
module github.com/sonroyaalmerol/snry-ai-logic

go 1.27

toolchain go1.27.5
```

Working tree is **not clean**. Another author has uncommitted edits:

```
$ git status --short
 M internal/worker/implement.go
 M internal/worker/kube.go
 M internal/worker/remote.go
 M internal/worker/skills.go
 M internal/worker/worker_test.go
$ git log --oneline -5
9b6cbad fix(worker): resolve pi-ollama-cloud extension from npm or git install
3eb6bdd feat(scout): add ssh and read-only kubectl remote scouting
04b666b feat(workflow): allow research outside the repo and on the web
3536df9 fix(engine): route execute follow-ups through plan
0c23c31 fix(engine): route plan/execute starts without findings to research
```

Baseline with those edits present:

```
$ go build ./...            # exit 0
$ go test ./...             # exit 0
ok  github.com/sonroyaalmerol/snry-ai-logic            7.5s
ok  .../cmd/snry-mwp                                  15.7s
ok  .../internal/agyhost                              1.8s
ok  .../internal/atomicfile                           (cached)
ok  .../internal/availability                         (cached)
ok  .../internal/engine                               5.0s
ok  .../internal/filelock                             (cached)
ok  .../internal/install                              0.2s
ok  .../internal/inventory                            (cached)
ok  .../internal/mcp                                  0.6s
ok  .../internal/modelconfig                          (cached)
ok  .../internal/ports                                (cached)
ok  .../internal/ports/portstest                      (cached)
ok  .../internal/router                               (cached)
ok  .../internal/rpc                                  1.3s
?   .../internal/rpc/rpctest                          [no test files]
ok  .../internal/skills                               (cached)
ok  .../internal/worker                               3.4s
?   .../internal/worker/workertest                    [no test files]
ok  .../internal/workflow                             (cached)
```

Baseline is **green**, including the uncommitted worker edits. There are no
pre-existing failures to exclude. `go vet ./...` is not part of the current CI
invocation order but passes locally.

## 2. Packages

```
$ go list ./...
github.com/sonroyaalmerol/snry-ai-logic
github.com/sonroyaalmerol/snry-ai-logic/cmd/snry-mwp
github.com/sonroyaalmerol/snry-ai-logic/internal/agyhost
github.com/sonroyaalmerol/snry-ai-logic/internal/atomicfile
github.com/sonroyaalmerol/snry-ai-logic/internal/availability
github.com/sonroyaalmerol/snry-ai-logic/internal/engine
github.com/sonroyaalmerol/snry-ai-logic/internal/filelock
github.com/sonroyaalmerol/snry-ai-logic/internal/install
github.com/sonroyaalmerol/snry-ai-logic/internal/inventory
github.com/sonroyaalmerol/snry-ai-logic/internal/mcp
github.com/sonroyaalmerol/snry-ai-logic/internal/modelconfig
github.com/sonroyaalmerol/snry-ai-logic/internal/ports
github.com/sonroyaalmerol/snry-ai-logic/internal/ports/portstest
github.com/sonroyaalmerol/snry-ai-logic/internal/router
github.com/sonroyaalmerol/snry-ai-logic/internal/rpc
github.com/sonroyaalmerol/snry-ai-logic/internal/rpc/rpctest
github.com/sonroyaalmerol/snry-ai-logic/internal/skills
github.com/sonroyaalmerol/snry-ai-logic/internal/worker
github.com/sonroyaalmerol/snry-ai-logic/internal/worker/workertest
github.com/sonroyaalmerol/snry-ai-logic/internal/workflow
```

Top level: `cmd/`, `internal/`, `adapters/{pi,agy}`, `workflows/mwp` (stage contracts).
There is **no `pkg/`** directory, and no public (non-`internal`) library package today.

Roles:

| Package | Role |
|---|---|
| `internal/ports` | Transport-neutral interfaces (`Host`, `Session`, `Models`, `Tools`, `UI`, `Env`) plus value types (`Marker`, `Entry`, `NewSessionSpec`, `Model`, `ModelRef`, `Current`, `CompleteRequest`…). Zero dependencies. |
| `internal/engine` | The Pi-extension-shaped MWP engine: tool/command dispatch, stage lifecycle, routing, compaction, sessions. |
| `internal/workflow` | Stage contracts, run store (`<agentDir>/workflows/mwp`), gating, intent classification, kickoff text, transitions, outcomes. |
| `internal/worker` | Subagent implementations behind tools (`agy_worker`, `implement_worker`), the `Runner` process seam, scout (`git`-backed read-only), remote/kube scouting, skills selection, feeds/activity logs. |
| `internal/router` | Model routing: classifier, ranking, tier/floor decisions, escalation. |
| `internal/modelconfig` | `mwp-models.json` schema (`Config`, `Preset`, `Router`, `Skills`) and loading. |
| `internal/availability` | Quota/availability probing (`agy models`, `agy usage --json`, provider quota endpoints), `AgyCatalog`, replacement selection. |
| `internal/inventory` | Model inventory merge (Pi list + `agy models` list), `Neither` diagnostics. |
| `internal/skills` | Skill discovery from roots, lexical/LLM selection, prompt blocks. |
| `internal/mcp` | Minimal MCP stdio server/client used by the agy plugin. |
| `internal/rpc` | The bidirectional JSON-RPC server (`snry-mwp serve`, protocol 1) that the Pi adapter and the agy MCP host consume. |
| `internal/agyhost` | `ports.Host` implementation for **agy as the host**: file-backed session inbox, MCP tool handler, hooks (`pre-tool-use`, `session-start`, `stop`). |
| `internal/atomicfile`, `internal/filelock`, `internal/install` | Small support packages. |

## 3. Exported API (trimmed `go doc -all`)

### internal/ports

```go
type Host interface {
	UI() UI
	Session() Session
	Models() Models
	Tools() Tools
	Env() Env
}

type Session interface {
	SessionID() string
	Cwd() string
	IsIdle() bool
	WaitForIdle(ctx context.Context) error
	CustomEntries(customType string) []json.RawMessage
	LastAssistantStop() string
	AppendEntry(customType string, data any)
	SendUserMessage(text string, opts SendOpts)
	NewSession(ctx context.Context, spec NewSessionSpec) (cancelled bool, err error)
}

type Models interface {
	Current() *Current
	Find(provider, id string) (ModelRef, bool)
	SetModel(model ModelRef) bool
	SetThinking(level string)
	APIKey(ctx context.Context, provider string) (string, error)
	Available(ctx context.Context) ([]Model, error)
	Complete(ctx context.Context, req CompleteRequest) (CompleteResponse, error)
}

type Tools interface { All() []string; Active() []string; SetActive(names []string) }
type Env interface { AgentDir() string; Now() time.Time; NewID() string }
type UI interface {
	Notify(level, msg string)
	SetStatus(key, text string)
	SetWidget(key string, lines []string)
	Select(ctx context.Context, title string, options []string) (string, bool)
	Editor(ctx context.Context, title, content string)
	HasUI() bool
}

type Marker struct { ID string; Stage int; Primary *Current }
type Entry struct { Type string; Data json.RawMessage }
type SendOpts struct { ExpandTemplates bool; DeliverAs string }
type SendSpec struct { Text string; Opts SendOpts }
type NewSessionSpec struct {
	Entries []Entry
	Setup   func(sessionID string) error
	Send    *SendSpec
}
type Current struct { Provider, ID, Thinking string }
type Model struct { Provider, ID, Name, ProviderName string }
type ModelRef struct { Provider, ID string }
type ModelInfo struct { CostIn, CostOut, CacheRead float64; ContextWindow, MaxTokens int }
type Message struct { Role, Content string; Timestamp int64 }
type ContentBlock struct { Type, Text string }
type CompleteRequest / CompleteResponse
type ClassifierQuestion / ClassifyRequest / ClassifierAnswer / ClassifyResult
type ModelClassifier interface { Classify(ctx, ClassifyRequest) (ClassifyResult, error) }
type ModelInfoer interface { Info(provider, id string) (ModelInfo, bool) }
func CapMaxTokens(models Models, ref ModelRef, limit int) int
func Keys(models []Model) []string
```

`ports.go` line references: `Marker` :64, `Entry` :75, `NewSessionSpec` :85, `UI` :119,
`Session` :128, `Models` :140, `Tools` :193, `Env` :199, `Host` :205.

### internal/engine

```go
func New(host ports.Host, runner worker.Runner, doer availability.Doer, cfg Config) *Engine
type Config struct {
	AgentDir        string
	PiAgentDir      string
	PiBinary        string
	ScoutExtension  string
	OllamaExtension string
	Endpoints       availability.Endpoints
	Models          modelconfig.Config
}
type Engine struct{ /* … */ }
func (e *Engine) Describe() Description
func Describe(models modelconfig.Config) Description
func (e *Engine) Execute(ctx context.Context, tool, callID string, params json.RawMessage, onUpdate Update) (ToolResult, error)
func (e *Engine) RunCommand(ctx context.Context, name, args string) error
func (e *Engine) OnSessionStart(ctx context.Context)
func (e *Engine) OnInput(ctx context.Context, ev InputEvent) InputResult
func (e *Engine) OnToolCall(ctx context.Context, ev ToolCallEvent) (*workflow.Block, map[string]any)
func (e *Engine) OnAgentEnd(ctx context.Context, ev AgentEndEvent)
func (e *Engine) OnAgentSettled(ctx context.Context, ev SettledEvent)
func (e *Engine) OnBeforeCompact(ctx context.Context, ev CompactionEvent) CompactionResult

type Update = worker.Update            // func(text string)
type ToolResult = worker.ToolResult    // {Text string; Details map[string]any; IsError bool}
type Description struct { Tools []ToolSpec; Commands []CommandSpec }
type ToolSpec struct { Name, Label, Description, PromptSnippet string; PromptGuidelines []string; Parameters json.RawMessage; ExecutionMode string; DefaultActive *bool }
type CommandSpec struct { Name, Description string }
type InputEvent struct { Text, Source string; HasImages bool }
type InputResult struct { Action InputAction; Text string; SendAfter *ports.SendSpec }
type ToolCallEvent struct { ToolName string; Input map[string]any }
type SettledEvent struct { Aborted bool }
type AgentEndEvent struct { LastAssistant AssistantMessage }
type AssistantMessage struct { StopReason, ErrorMessage string }
type CompactionEvent / CompactionResult
```

Key constants: `ToolMWPStart = "mwp_start"`, `ToolMWPControl = "mwp_control"`,
`ToolMWPHandoff = "mwp_handoff"`, `CmdMWP = "mwp"`, `CmdMWPBegin = "mwp-begin"`,
`CmdMWPNext = "mwp-next"`, `CmdMWPPause = "mwp-pause"`, `CmdMWPContinue = "mwp-continue"`,
`CmdMWPOverride = "mwp-override"`, `DeliverAsSteer = "steer"`, `BeginCommand = "/mwp-begin --inherit"`,
`DispatchMWP = "/mwp"`, `NextAuto = "/mwp-next --auto"`.

### internal/workflow

```go
var Stages = [4]StageSpec{
	{Name: "research", Label: "Research", Folder: "01_research", Artifact: "research.md"},
	{Name: "design",   Label: "Design",   Folder: "02_design",   Artifact: "design.md"},
	{Name: "plan",     Label: "Plan",     Folder: "03_plan",     Artifact: "plan.md"},
	{Name: "execute",  Label: "Execute",  Folder: "04_execute",  Artifact: "execution.md"},
}
const StageResearch = 0; StageDesign = 1; StagePlan = 2; StageExecute = 3
const MarkerType = "mwp-stage"; StageStartedType = "mwp-stage-started"; WorkerReceiptType = "mwp-worker-receipt"
const HandoffBytes = 16384; MaxRecoveries = 2; MaxNudges = 2

type Store struct { AgentDir string }
func New(agentDir string) Store
func (s Store) Workspace() string                       // <agentDir>/workflows/mwp
func (s Store) RunsDir() string                        // <agentDir>/workflows/mwp/runs
func (s Store) RunDir(id string) string
func (s Store) ContractPath(stage int) string          // <ws>/stages/NN_x/CONTEXT.md
func (s Store) StageOutput(id string, stage int) string
func (s Store) ArtifactPath(id string, stage int) string
func (s Store) CreateRun(opts CreateRunOpts) (id, taskPath string, err error)
func (s Store) Kickoff(id string, stage int, extra []string) (string, error)
func (s Store) SaveHandoff / ReadHandoff / ReadState / SaveState / UpdateState
func (s Store) AssertActive(marker ports.Marker, sessionID string) (State, error)
func (s Store) AcquireAdvanceLock(id string) (func() error, error)
func (s Store) AppendNote / WriteNote / CopyRecovery / RecoveryPaths / StageListProblem / StageReadProblem

type Outcome string
var ErrStageClosed = errors.New(ErrStageSessionClosed)
func StageMarker(sess EntryReader) (ports.Marker, bool)
func HasWorkerReceipt(sess EntryReader, id, stage string) bool
func HandoffProblem(stage int, outcome Outcome, discover, implement bool) string
func PlanTransition(stage int, outcome Outcome, recoveries int, override bool) Transition
func BindStageWorker(marker ports.Marker, params *WorkerParams) *Block
func IsSteer / IsQuestion / IsVague / IsWorkflowControl / NeverStarts / ShouldStartWorkflow…
func NudgeText(stage int) string
func StageIndex(name string) (int, bool); ValidStage(int) bool; ValidRunID(string) bool
```

### internal/worker

```go
type Runner interface {
	Run(ctx context.Context, name string, args []string, opts RunOpts, onLine func(string)) (Result, error)
}
type RunOpts struct { Env []string; Cwd string; Stdin io.Reader; Timeout, Idle time.Duration; MaxBuffer int }
type Result struct { Stdout, Stderr string; Code int; Killed, Truncated bool }
type ExecRunner struct { Env []string }         // os/exec, setpgid, idle+timeout watchdog
type Update func(text string)
type ToolResult struct { Text string; Details map[string]any; IsError bool }

type AgyWorker struct{ /* … */ }
func NewAgyWorker(deps Deps) *AgyWorker
func (w *AgyWorker) Execute(ctx context.Context, params AgyParams, onUpdate Update) (ToolResult, error)
type AgyParams struct { Prompt string; Model string; Stage string; RunID string; ReviewPaths []string }

type ImplementWorker struct{ /* … */ }
func NewImplementWorker(deps Deps) *ImplementWorker
func (w *ImplementWorker) Execute(ctx, params ImplementParams, onUpdate Update) (ToolResult, error)

type Deps struct {
	Host ports.Host; Runner Runner; Agy *availability.AgyCatalog; Doer availability.Doer
	Endpoints availability.Endpoints; Store workflow.Store; Config Config
	Widgets *Widgets; Escalator *router.Escalator; Classifier *router.Classifier
}
type Config struct { PiAgentDir, PiBinary, ScoutExtension, OllamaExtension string; Models modelconfig.Config }

func ScoutFiles/ScoutSearch/ScoutRead/ScoutSkill(ctx…, runner Runner, …) (string, error)
func ReviewDiff(ctx, runner, cwd string, paths []string) (string, error)
func RunImplementer(ctx, runner Runner, cfg Config, agentDir, model, prompt, cwd string, feed *Feed) (ImplementResult, error)
func GeminiQuota / GeminiReading (agy usage, via availability)
func NewAgyCatalog(runner Runner) *availability.AgyCatalog
type AgyParser struct{ … }; func NewAgyParser() *AgyParser; func (p *AgyParser) Parse(map[string]any) []string
type Feed / Widgets / LogFile / Targets / SSHTarget / KubeTarget / RemoteDeps / KubeDeps
const ToolAgyWorkerName = "agy_worker"; ToolImplementWorkerName = "implement_worker"
const RoleResearch = "research"; RoleReview = "review"; RoleImplementer = "implementer"
```

### internal/router

```go
type Escalator struct{ /* … */ }
func NewEscalator() *Escalator
func (e *Escalator) Prepare(cfg modelconfig.Router, key, stage string, keys []string) (modelconfig.Router, map[string]bool, int)
func (e *Escalator) Record(key, model string)

type Classifier struct{ /* … */ }; func NewClassifier() *Classifier; func DefaultClassifier() *Classifier
func (c *Classifier) Verdict(ctx, models ports.Models, cfg modelconfig.Router, prompt string, ready bool) (Verdict, string, error)
func (c *Classifier) Distribution(ctx, …) (map[string]float64, string)
func Order(ctx context.Context, deps Deps, stage, prompt string, keys []string) Decision
type Deps struct{ … }; type Decision struct{ … }; type Action struct{ … }; type Snapshot struct{ … }
func Rank / DecideStage / PickImplementer / SelectSkills / Prior / Aggregate / ParseCSV / ParseCategories
func LoadSnapshot(path string) (Snapshot, error); func WriteSnapshot(path string, snap Snapshot) error
const SnapshotName = "mwp-livebench.json"
```

### internal/modelconfig

```go
const FileName = "mwp-models.json"; const AntigravityProvider = "antigravity"
type Config struct {
	MaxTokens map[string]int; Presets []Preset; Scouts, Implementers, Antigravity, Reviewer, Compaction, Preferences []string
	ExcludeProviders []string; Router *Router; Skills *Skills
}
func Load(agentDir string, override json.RawMessage) (Config, error)
func Path(agentDir string) string
func (c Config) PresetFor(provider, id string) Preset
func (c Config) RouterConfig() Router; func (c Config) SkillsConfig() Skills
func (c Config) Excluded(provider string) bool; func (c Config) ExcludedKey(key string) bool
func (c Config) MaxTokensFor(model string) int; func (c Config) Validate() error

type Preset struct { Name string; Match []string; KickoffExtra []string; Nudge string; MaxNudges *int; LenientArgs bool; IntentVerbs []string }
func BuiltinPresets() []Preset
type Router struct { /* ~30 fields: thresholds, tiers, priors, aliases… */ }
func DefaultRouter() Router
type PrimaryRouter struct { Enabled bool; Followup, Stage, Start, Veto *float64; StageSwitch *bool; TimeoutMs int }
type Skills struct { Mode string; Max int }
type Thresholds struct { Followup, Stage, Start, Veto float64; StageSwitch bool; TimeoutMs int }
type Traits struct { Family string; Open, Known bool; Tier Tier }
func AntigravityID(key string) string; func AntigravityKey(id string) string; func IsAntigravity(key string) bool
```

### internal/agyhost

```go
const StateDirEnv = "SNRY_MWP_AGY_DIR"; ModelEnv = "SNRY_MWP_AGY_MODEL"; WorkspaceEnv = "SNRY_MWP_AGY_WORKSPACE"
type Options struct { StateDir, Cwd, Home string; Getenv func(string) string; Runner worker.Runner; Doer availability.Doer; Endpoints availability.Endpoints; Log io.Writer; Now func() time.Time; NewID func() string }
func NewEngine(ctx context.Context, opts Options) (*Host, error)
type Host struct { Engine *engine.Engine; /* … */ }
func (h *Host) UI/Session/Models/Tools/Env …          // implements ports.Host, ports.UI, ports.Models, ports.Tools, ports.Env
func (h *Host) Drain(ctx context.Context, eng Commander) ([]string, []Notice)
func (h *Host) Pending() int; Nudges/SetStatus/Statuses/TakeNotices
func (h *Host) StateDir() string; func (h *Host) PiAgentDir() string; func (h *Host) SessionPath() string
type Commander interface { OnAgentSettled(ctx, engine.SettledEvent); OnSessionStart(ctx); RunCommand(ctx, name, args string) error }
type Executor interface { Commander; Describe() engine.Description; OnToolCall(…) (*workflow.Block, map[string]any); Execute(…) (engine.ToolResult, error) }
type Handler struct{ … }; func NewHandler(host *Host, eng Executor) *Handler
func (h *Handler) Tools() []mcp.Tool; func (h *Handler) Call(ctx, name string, args json.RawMessage, progress func(string)) (mcp.Result, error)
func RunHook(ctx context.Context, event string, stdin io.Reader, stdout, stderr io.Writer, deps HookDeps) int
func StateDir(getenv func(string) string, home string) string
func SessionPath(ctx context.Context, stateDir, cwd string, runner worker.Runner) string
func RepoRoot(ctx, cwd string, runner worker.Runner) (string, error)
```

### internal/availability

```go
type AgyCatalog struct{ … }; func NewAgyCatalog(runner CommandRunner) *AgyCatalog
func AgyModels(ctx context.Context, runner CommandRunner) ([]ports.Model, error)   // runs `agy models`
func ParseAgyModels(stdout string) []ports.Model
type Doer interface{ … }; func DefaultDoer() Doer
type Endpoints struct{ … }; type Availability struct{ Status Status; Detail string }
type Reading struct{ Availability; Util float64; HasUtil bool }; type Route …
func ChooseReplacement(…), SaveReplacement/ClearReplacement/ReplacementPath, SelectReplacementTitle, ResolveModel, QuotaFirst, QuotaHeadroom, GeminiRemainingText…
const AgyModelsTimeout = 20 * time.Second; AgyCatalogTTL = 10 * time.Minute; AgyProviderName = "Antigravity"
const DefaultGLMURL / DefaultMimoURL / DefaultGoURL; ProviderZAI/Ollama/OpenCodeGo; GeminiModelsGroup = "Gemini Models"
```

Quota probing runs `agy usage --json` (`availability/quota.go:404`) and parses the
`command.data.groups[].buckets[]` payload (`remaining_fraction`, `reset_time`).

### internal/skills, internal/mcp, internal/rpc, internal/inventory

```go
// skills
type Skill struct{ Name, Description, Path, Dir string }; func Discover(roots []string) []Skill
func Roots(piAgentDir, home, repoRoot string) []string
func Lexical(prompt string, all []Skill, n int) []Skill
func Block(list []Skill, access Access) string; func BlockIndex(list []Skill, access Access) string

// mcp
func Serve(ctx context.Context, r io.Reader, w io.Writer, h Handler, info ServerInfo) error
type Handler interface{ … }; func ClientFromContext(ctx) *Client; type Tool struct{ Name, Description string; InputSchema json.RawMessage }

// rpc
func NewConn(r io.Reader, w io.Writer) *Conn; type Server; func NewServer(conn *Conn, opts ...ServerOption) *Server
func WithRunner(worker.Runner) / WithDoer(availability.Doer) / WithEndpoints / WithVersion
type InitParams struct { AgentDir, PiBinary, ScoutExtension, OllamaExtension string; Models json.RawMessage }
const Protocol = 1
MethodInit "init", MethodDescribe "describe", MethodEventSessionStart "event.session_start",
MethodEventInput "event.input", MethodEventToolCall "event.tool_call", MethodEventAgentEnd "event.agent_end",
MethodEventAgentSettled "event.agent_settled", MethodEventBeforeCompact "event.before_compact",
MethodToolExecute "tool.execute", MethodCommandRun "command.run", MethodSetupRun "setup.run",
MethodToolUpdate "tool.update", MethodCancel "$/cancel"
Host→client methods: ui.notify/setStatus/setWidget/select/editor/hasUI, session.sessionId/cwd/isIdle/
waitForIdle/customEntries/lastAssistantStop/appendEntry/sendUserMessage/newSession,
models.current/find/info/setModel/setThinking/available/apiKey/complete/classify,
tools.all/active/setActive, env.agentDir/now/newId

// inventory
type Set struct{ Pi []ports.Model; Agy []ports.Model; /* … */ }
func NewSet(pi []ports.Model, piErr error, agy []ports.Model, agyErr error) Set
type Missing struct{ … }; func Neither(role string, agy, pi *Missing) *Missing
```

## 4. Internal import closure

```
$ go list -deps ./internal/engine ./internal/workflow | grep snry-ai-logic
internal/atomicfile
internal/modelconfig
internal/ports
internal/availability
internal/inventory
internal/skills
internal/filelock
internal/workflow
internal/router
internal/worker
internal/engine
```

Eleven packages: `atomicfile, modelconfig, ports, availability, inventory, skills,
filelock, workflow, router, worker, engine`. Direct imports per package:

```
engine       -> availability, modelconfig, ports, router, worker, workflow
workflow     -> atomicfile, filelock, modelconfig, ports
worker       -> availability, inventory, modelconfig, ports, router, skills, workflow
availability -> atomicfile, modelconfig, ports
router       -> atomicfile, availability, inventory, modelconfig, ports, skills, workflow
modelconfig  -> (none)
ports        -> (none)
```

## 5. How `cmd/snry-mwp` wires the engine

`cmd/snry-mwp/main.go` subcommands: `serve`, `scout`, `version`, `describe`, `router`,
`mcp`, `hook`, `install`, `uninstall`; plus the askpass helper mode keyed by
`SNRY_MWP_ASKPASS`.

- `serve` (`main.go:356`) creates `rpc.NewConn(os.Stdin, os.Stdout)` and
  `rpc.NewServer(conn, rpc.WithVersion(version))`, then `conn.Serve(ctx)` with
  SIGINT/SIGTERM.
- `rpc.Server.init` (internal/rpc/server.go:164) loads `modelconfig.Load(agentDir, override)`
  and builds `engine.New(s.host, s.runner, s.doer, engine.Config{AgentDir, PiAgentDir,
  ScoutExtension, OllamaExtension, Endpoints, Models})`.
  `s.host` is `newRemoteHost(conn)` — a `ports.Host` whose every method is a JSON-RPC call
  back to the frontend (`ui.*`, `session.*`, `models.*`, `tools.*`, `env.*`).
- `describe` prints `engine.Describe(models)` so the adapter can register tools/commands.
- `scout` runs the read-only `worker.Scout*` functions directly.
- `mcp` runs `mcp.Serve(..., agyhost.NewHandler(host, engine), …)` for the agy plugin.
- `hook` runs `agyhost.RunHook` for agy `PreToolUse`/`SessionStart`/`Stop`.
- `install` writes `plugin.json`, `mcp_config.json`, `hooks.json`, links `adapters/agy` into
  agy's plugin dir and copies `workflows/mwp` into `<state>/workflows/mwp`.

The engine therefore has **no dependency on Pi**: it depends on `ports.Host` and a
`worker.Runner`, both of which `cmd/snry-mwp` supplies.

## 6. The seam (G3): how a stage invokes a worker/agent

There are two independent seams, both caller-supplied:

### 6.1 Primary agent session — `ports.Host` → `ports.Session`

The engine never talks to a model or a CLI directly for stage work. It drives the
primary agent through `ports.Session`:

- `engine.New(host ports.Host, …)` (`internal/engine/engine.go:107`) stores `host` as
  `e.host` (`engine.go:89`).
- Starting a stage (`sessions.go:423 startStage`) calls
  `e.host.Session().NewSession(ctx, ports.NewSessionSpec{Entries: [mwp-stage marker],
  Setup: save state, Send: &ports.SendSpec{Text: "/mwp-begin --inherit"}})`.
- `SyncSession`/`OnSessionStart` reads the marker back via `Session.CustomEntries("mwp-stage")`
  and `sessions.go:331 activateStage` narrows the tool set with `Host.Tools().SetActive`.
- The stage prompt is produced **by the engine**: `cmdMWPBegin` (`sessions.go:493`) checks
  `Session.CustomEntries("mwp-stage-started")`, then
  `workflow.Store.Kickoff(id, stage, preset.KickoffExtra)` (`workflow/kickoff.go:9`) and
  `sess.SendUserMessage(kickoff, ports.SendOpts{})` (`sessions.go:532`).
- Follow-ups/nudges go through the same call: `sessions.go:268` (nudge),
  `sessions.go:532` (kickoff), `sessions.go:236` (`/mwp`), `sessions.go:249`
  (`/mwp-next --auto`), `sessions.go:697` (`Operator override: %s`, `DeliverAs: "steer"`).
- Turn end is reported by the host: `OnAgentSettled(ctx, SettledEvent{Aborted})`
  (`sessions.go:227`) schedules the next stage by sending `/mwp-next --auto`, and
  `OnInput` (`sessions.go:188`) classifies operator messages (question / steer / workflow
  control) and returns `SendAfter` text+opts.
- Outcomes come from the model calling the `mwp_handoff` tool:
  `Engine.Execute(ctx, "mwp_handoff", callID, params, onUpdate)` →
  `ToolResult{Text string; Details map[string]any; IsError bool}`.

So an embedder implements `ports.Host` (five sub-interfaces) and the engine runs in-process.
`internal/agyhost.Host` is the existing proof: it is a `ports.Host` for agy-as-host with a
file-backed inbox (`session.go:189` appends to `outbox`, `pump.go:52 Drain` hands the text to
agy's MCP turn). It spawns no process (`grep exec internal/agyhost/*.go` → no matches).

### 6.2 Subagents — `worker.Runner`

`worker.Runner` (`internal/worker/runner.go:40`) is a one-method process seam:

```go
type Runner interface {
	Run(ctx context.Context, name string, args []string, opts RunOpts, onLine func(string)) (Result, error)
}
```

`Engine` holds the injected runner (`engine.go:89`, defaulted to `worker.ExecRunner{}` at
`engine.go:113`) and passes it into `worker.Deps` (`engine.go:118`), from where every
subagent invocation goes:

- review/`agy_worker`: `internal/worker/orchestrate.go:465`
  `runner.Run(ctx, "agy", []string{"--model", id, "--mode", "plan", "--sandbox",
  "--output-format", "stream-json", "--print-timeout", "170s", "--print", task + AgyPromptSuffix}, …)`
- implementation/`implement_worker`: `internal/worker/implement.go:142`
  `runner.Run(ctx, "agy", []string{"--model", id, "--dangerously-skip-permissions",
  "--output-format", "stream-json", "--print-timeout", "2400s", "--print", prompt}, …)`
  (a Pi subprocess is the alternative at `implement.go:193`).
- scout: `internal/worker/scout.go:110,146,181` (`git ls-tree`, `git grep`, `git show`),
  `scout.go:326` (Pi scout extension).
- availability: `internal/availability/agy.go:103` (`agy models`),
  `quota.go:404` (`agy usage --json`).
- engine's git probe: `engine.go:210` (`git rev-parse --verify HEAD`).

Result shape: `worker.Result{Stdout, Stderr string; Code int; Killed, Truncated bool}` and
the per-line callback; `worker.AgyParser` turns the `--output-format stream-json` NDJSON into
feed lines.

**Verdict (G3): PASS.** A caller can supply both seams in-process:
`engine.New(myHost, myRunner, myDoer, cfg)`. No fork/exec of `snry-mwp` is required, and no
package outside `internal/` is needed if a facade is added (see §9).

## 7. How `adapters/pi` drives `snry-mwp`

`adapters/pi/package.json` → Pi package with `extensions: ["./index.ts"]`.
`adapters/pi/index.ts`:

- Spawns `snry-mwp serve` as a child process (`spawn(this.binary, ["serve"])`), binary from
  `SNRY_MWP_BIN`, `bin/snry-mwp`, or `PATH` (`bin.ts`).
- Speaks **newline-delimited JSON-RPC 2.0**, protocol `1`, over the child's stdin/stdout.
  Frames: `{jsonrpc,id,method,params}` / `{jsonrpc,id,result|error}` /
  notifications `{jsonrpc,method,params}`. `Link.call` correlates by numeric id; the `$/cancel`
  notification aborts a server→client request (`CancelNotification` equivalent); server
  notifications are `tool.update`.
- Startup: `init {agentDir, scoutExtension}` → `{protocol, version}`; then
  `describe --agent-dir` (separate process) to register tools and commands.
- Host methods implemented by the adapter (`link.peer`): `ui.notify|setStatus|setWidget|select|editor|hasUI`,
  `session.sessionId|cwd|isIdle|waitForIdle|customEntries|lastAssistantStop|appendEntry|sendUserMessage|newSession`,
  `models.current|find|info|setModel|setThinking|available|apiKey|complete|classify`,
  `tools.all|active|setActive`, `env.agentDir|now|newId`, `setup.run`.
- Engine→adapter events: `event.session_start`, `event.input`, `event.tool_call`,
  `event.agent_end`, `event.agent_settled`, `event.before_compact`;
  tool calls come back as `tool.execute {ctx, tool, callId, params}` (long-running, with
  `tool.update` notifications) and commands as `command.run {ctx, name, args}`.
- `ctx` (a per-call token) scopes each request to a Pi `ExtensionContext` so concurrent
  sessions do not mix.

Operator steer/follow-up routing in the Pi adapter:

1. `pi.on("input")` forwards `{ctx, text, source, hasImages}` to `event.input`.
2. `Engine.OnInput` classifies the text (workflow control, question, steer, follow-up,
   vague) and returns `{action: "handled"|"transform", text, sendAfter}`.
3. `sendAfter` is delivered by the adapter with `pi.sendUserMessage(text, {deliverAs: "steer"|"followUp", expandPromptTemplates})`.
4. Inside a stage, `/mwp-override` records the instruction to `overrides.md`; the engine
   sends `Operator override: %s` with `DeliverAs: "steer"` into the running stage, and
   `KickoffOverridesFmt` injects the file into every later stage kickoff.
5. The adapter also implements Pi's native `steer`/`followUp` queue through the same
   `session.sendUserMessage` host method, with the `deliverAs` option.

There is **no path** from the Pi frontend to a raw prompt: the frontend only sees engine
tools/commands plus operator text that the engine routes.

## 8. `adapters/agy` and `internal/agyhost`

`adapters/agy` is a **static plugin** for the agy CLI, not a driver: `plugin.json`,
`mcp_config.json` (server `mwp` running `<prefix>/bin/snry-mwp mcp`), `hooks.json`
(`PreToolUse`, `SessionStart`, `Stop`), `rules/mwp.md`, README.

`internal/agyhost` is what that plugin runs:

- `Host` implements `ports.Host` for agy-as-host: `models` come from
  `mwp-models.json` + `agy models`; `Models.Complete`/`APIKey` return
  `ErrUnsupported` because **agy runs the model** (`host.go:25`).
- `Session` is a JSON file per repo root (`sessions/<key>.json`) holding
  `{sessionId, cwd, entries, nudges, active}`; `SendUserMessage` enqueues into
  `outbox`; `Drain` (`pump.go:52`) is called by the MCP tool handler to inject the queued
  stage text into the current agy turn and to run commands (`/mwp…`) via `Commander`.
- `RunHook` (`hook.go`) enforces stages from inside agy: `pre-tool-use` denies calls the
  active stage forbids (`DecisionDeny`), `session-start` injects notices/instructions,
  `stop` nudges when a stage ended without a handoff. State comes from
  `SNRY_MWP_AGY_DIR`.
- It spawns **no** process, has **no** ACP client, and uses agy only as the surrounding CLI:
  agy flags are never built here. Per-stage context is a *new agy conversation* opened by
  the plugin's `SessionStart` + `/mwp-begin` flow, with the stage marker stored in the
  session file's `entries`.
- The implementer/reviewer subagents are still separate `agy --print` processes
  (§6.2), including `--dangerously-skip-permissions` for the implementer.

Consequence for snry-agy: `agyhost` is **not** an ACP driver and is not a candidate for
promotion; the ACP client must be new. Its `ports.Host` shape is, however, the exact
contract a new in-process host must satisfy.

## 9. Promotion set (G4)

Needed by an snry-agy binding that embeds the engine and supplies `ports.Host` +
`worker.Runner`:

| Package | Why |
|---|---|
| `ports` | `Host`/`Session`/`Models`/`Tools`/`UI`/`Env` + value types the host must return |
| `engine` | `New`, `Config`, `Execute`, `RunCommand`, `On*`, `Describe`, event/result types |
| `workflow` | `Store`, `Block`, `Outcome`, `State`, marker types used in signatures |
| `worker` | `Runner`, `RunOpts`, `Result`, `Update`, `ToolResult`, tool-name constants |
| `availability` | `Doer`, `Endpoints`, `AgyCatalog`, `DefaultDoer` (parameter types of `engine.New`) |
| `modelconfig` | `Config`, `Load`, `Path`, `Preset` (`engine.Config.Models`) |

Closure = 11 packages (`router`, `inventory`, `skills`, `atomicfile`, `filelock` are pulled
in transitively but never named by snry-agy). That is **more than 6**, so the plan's facade
fallback applies: one new public package `mwp/` in snry-ai-logic with type aliases and
function vars re-exporting the six packages above. It may import `internal/*` because it
lives in the same module.

An extra, independent reason to avoid `git mv`: `internal/worker` currently carries another
author's **uncommitted** edits (implement/kube/remote/skills/tests). Moving that directory
would stage and rename those files, which this pass must not touch.

## 10. Pi adapter check (exact commands)

From `Taskfile.yml` and `.github/workflows/ci.yml`:

```
task build                                   # go build -ldflags "-X main.version=…" -o bin/snry-mwp ./cmd/snry-mwp
task test                                    # go vet ./... && go test ./...
go build -o bin/snry-mwp ./cmd/snry-mwp
gofmt -l ./internal                          # must be empty
go build ./... && go vet ./...
go test -race -count=1 ./...                 # SNRY_MWP_REQUIRE_PI=1 in CI
go test -count=1 -run TestPiAdapterSmoke -v .   # SNRY_MWP_REQUIRE_PI=1 in CI
node adapters/pi/tests/smoke.mjs             # needs pi on PATH; SNRY_MWP_BIN overrides the binary
```

`TestPiAdapterSmoke` (`adapter_test.go:15`) builds `snry-mwp` into a temp dir, runs
`node adapters/pi/tests/smoke.mjs` with `SNRY_MWP_BIN`, and skips unless `pi` and `node`
are on `PATH` (fails instead when `SNRY_MWP_REQUIRE_PI=1`). Locally, with Pi installed at
`/home/rex/.pi/agent/install/...`, the smoke test is runnable but was **not** executed in
this pass (it needs a full Pi run); the Go-level checks in §1 were.
