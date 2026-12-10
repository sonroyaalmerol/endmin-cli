# Gate assertions (Step 0d)

Run: `run-A1eIsI`, recovery pass 1, 2026-12-09. Evidence lived in the survey of the
external workflow module (since ported into `internal/endmin`, so the survey is gone),
`docs/ref/agy-acp.md`, `docs/ref/pi-rpc.md` and the probe artifacts under `/tmp/acpprobe`,
`/tmp/acp-*.log` (outside the repository).

| Gate | Verdict |
|---|---|
| G1 — ACP over newline JSON-RPC 2.0 with `initialize`, `session/new`, `session/prompt`, `session/cancel`, `session/update`, `session/request_permission` | **PASS** (all but `session/request_permission` exercised live; that method is defined by the public schema and referenced by the binary — see G2) |
| G2 — a permission request was observed in a non-bypass mode | **FAIL** (unobservable: account model quota is 0 for every model; no turn reached a tool call) |
| G3 — the engine can be driven in-process with a caller-supplied worker, or agyhost can be swapped | **PASS** (`ports.Host` + `worker.Runner` seams) |
| G4 — the promotion closure is pure moves and the baseline is green | **PASS with fallback** (baseline green; closure is 11 packages, so the public `endmin/` facade is used instead of moves) |
| G5 — a toolchain exists for `go 1.27` | **PASS** (`go1.27.5`, `GOTOOLCHAIN=auto`) |

## G1 — ACP transport: PASS

`agy acp` (1.5.22) speaks JSON-RPC 2.0 over stdio with `\n` framing. Live probes:

- `initialize {protocolVersion:1, clientCapabilities:{fs:{readTextFile:true,writeTextFile:true},terminal:false}}`
  → `{protocolVersion:1, agentCapabilities:…, agentInfo:{name:"Antigravity ACP Server",version:"1.5.22"}, authMethods:[…4…]}`.
- `session/new {cwd, mcpServers:[]}` → `{sessionId, models{availableModels[20],currentModelId}, modes{default,accept-edits,plan}, configOptions[model,thought_level,mode], _meta.antigravity.tier}`.
- `session/prompt {sessionId, prompt:[{type:"text",text:…}]}` → `session/update` notifications
  plus `{stopReason:"end_turn"}`.
- `session/cancel {sessionId}` sent as a **notification** 50 ms into a prompt → the pending
  prompt resolves with `{stopReason:"cancelled"}`; the next prompt still works.
- `session/close {sessionId}` → `{}`.
- `session/set_mode`, `session/set_model`, `session/set_config_option` all exist and answer
  `{}` / `{configOptions:[…]}`; an invalid mode value returns `-32602 "Unknown mode: nonsense"`.
- Observed `session/update` kinds: `available_commands_update`, `usage_update`,
  `agent_message_chunk`, `session_info_update`, `current_mode_update`,
  `config_option_update`.
- `agy acp` rejects `--model`, `--effort` and `--mode` (`Error: flags provided but not
  defined: -mode`), so per-stage configuration must go through the session methods.

`session/request_permission` was **not** emitted (see G2). Its wire shape is taken from the
public ACP v1 schema:
`{sessionId, toolCall:ToolCallUpdate (only toolCallId required), options:[{optionId,name,kind}]}`
answered with `{outcome:{outcome:"selected",optionId}}` or `{outcome:{outcome:"cancelled"}}`.

## G2 — permission request observed: FAIL

No mode produced a permission request. The account has no model quota, so no turn can reach
a tool call:

```
$ agy -p "Reply with exactly: ok"
RESOURCE_EXHAUSTED (429) Individual quota reached. Resets in 72h34m43s.
$ agy --model claude-sonnet-5-5-low -p "Reply with exactly: ok"
RESOURCE_EXHAUSTED (429) Third-party quota reached. Resets in 76h10m42s.
$ agy usage --json
Gemini Models weekly remaining_fraction 0 (reset 2026-12-12T22:12:06Z)
Claude and GPT models weekly remaining_fraction 0 (reset 2026-12-13T01:48:07Z)
```

Fallback attempts (plan G2): all three ran and all saw 0 permission requests and
`stopReason:"end_turn"`:

1. `--mode plan` as an argv flag → rejected by the parser; the plan-mode equivalent via
   `session/set_mode {modeId:"plan"}` → no tool call.
2. default mode (no flag) → no tool call.
3. `accept-edits` via `session/set_mode {modeId:"accept-edits"}` → no tool call.

Confounders excluded: the probe cwd was `/tmp/acpdir-*`, which is outside the trusted
workspace (`~/.gemini/antigravity-cli/settings.json` → `{"trustedWorkspaces":["/home/rex"]}`),
and `--dangerously-skip-permissions` was never passed.

**Consequence.** The permission path cannot be verified until the account has quota again
(after 2026-12-12 / 2026-12-13) or the operator supplies another authenticated account or a
key. Re-running the probe then is a single `session/prompt` in an untrusted temp dir and
takes seconds; `/tmp/acpprobe` is the harness to reuse. Under the plan's rule
("Any FAIL → `workflow_handoff blocked` with the evidence") this gate alone blocks the
downstream steps that depend on it, unless the orchestrator explicitly accepts the
schema-derived shape.

Why the rest of the design still stands on the schema: agy's own binary contains
`session/request_permission`, permission option kinds (`allow_once`/`reject_once`-class),
permission presets (`permission.json`, `PERMISSION_GRANT_LIST_DENY`) and the error string
`session/request_permission RPC failed: %v`. It did not use `fs/*` or `terminal/*` at all in
the probe, so a client that advertises `fs.readTextFile`/`writeTextFile` must be ready for
either behaviour, and `terminal` can stay `false`.

## G3 — embedding seam: PASS

The workflow engine is already host-agnostic and runs in-process:

- `engine.New(host ports.Host, runner worker.Runner, doer availability.Doer, cfg engine.Config) *engine.Engine`
  (`internal/engine/engine.go:107`).
- The primary agent is driven only through `ports.Host` → `ports.Session`
  (`NewSession`, `SendUserMessage`, `CustomEntries`, `AppendEntry`, `WaitForIdle`,
  `LastAssistantStop`, `SessionID`, `Cwd`): `sessions.go:423`, `:493`, `:532`, `:268`,
  `:236`, `:249`, `:697`, `:188`, `:227`, `:331`.
- Stage prompts are engine-produced: `workflow.Store.Kickoff` (`workflow/kickoff.go:9`) fed to
  `Session.SendUserMessage`; outcomes come back as the `workflow_handoff` tool result.
- Subagents (`agy_worker`, `implement_worker`, scout, availability) go through the injected
  `worker.Runner` (`internal/worker/runner.go:40`): `orchestrate.go:465`,
  `implement.go:142`, `scout.go:110/146/181/326`, `availability/agy.go:103`,
  `availability/quota.go:404`.
- `internal/agyhost.Host` is an existing `ports.Host` implementation for agy-as-host (file
  backed inbox, MCP handler, hooks). It spawns no process and speaks no ACP, so it is proof
  of the seam but not reusable as an ACP driver.

Paths not taken: the agyhost spawn-seam fallback (unnecessary, the host seam is public), and
alternative B (wrapping the engine binary as a subprocess adapter). Both remain viable if a
later pass finds `ports.Host` insufficient. Consequence for the design: endmin-cli supplies
`ports.Host` (session → ACP) and may leave `worker.Runner` as `worker.ExecRunner` or replace
it with an ACP-backed runner for the subagent tools. The engine now lives in-tree at
`internal/endmin`, so no external adapter binary or extension is involved.

## G4 — promotion: PASS with facade fallback

Baseline: `go build ./...`, `go vet ./...` and `go test ./...` all exit 0 **with** the other
author's uncommitted `internal/worker/*` edits. No pre-existing failures.

Closure of `engine` + `workflow` = 11 packages:

```
internal/atomicfile  internal/availability  internal/engine     internal/filelock
internal/inventory   internal/modelconfig    internal/ports      internal/router
internal/skills      internal/worker        internal/workflow
```

That is more than the plan's 6-package limit for pure moves, so the fallback applies:
**one public facade `endmin/`** in the workflow module (now `internal/endmin/endmin.go`) exporting type aliases and function vars for
the six packages an embedder names — `ports`, `engine`, `workflow`, `worker`,
`availability`, `modelconfig` — while `router`, `inventory`, `skills`, `atomicfile` and
`filelock` stay internal and are reached through those aliases.

Second, independent reason for the fallback: `internal/worker` carries another author's
uncommitted edits (`implement.go`, `kube.go`, `remote.go`, `skills.go`, `worker_test.go`).
A `git mv internal/worker …` would stage and rename those files, which this pass must not
touch. The facade adds files and touches nothing that is already modified.

Promotion would need (if the facade is rejected later): the 11 packages above moved to
`pkg/<name>` (no existing `pkg/`, top-level names `workflows/`, `adapters/`, `cmd/` must not
collide), then all import lines rewritten and `gofmt -l .` empty, with
`go build/vet/test ./...` and `sh scripts/lint.sh` still green.

## G5 — toolchain: PASS

Local `go1.27.5` satisfies `go 1.27` / `toolchain go1.27.5`; `GOTOOLCHAIN=auto` is set, so
the same directive can be used in endmin-cli without a download.

## Virtual-path gating and the native redirect

Run files no longer live at `<agentDir>/workflows/endmin`. They are keys in
`<agentDir>/workflow-store.db`, presented by `workflow.Store.FS` (`internal/endmin/vfs`) as a
filesystem rooted at that path. Gating therefore has two branches, and the virtual branch
runs first.

- `workflow_read`, `workflow_ls`, `workflow_grep`, `workflow_knowledge_search`, the ACP `fs/read_text_file`
  hook and the `llm` mount all resolve a request with `Store.FS.Contains`/`Rel`.
  `workflow.StageReadProblem` and `StageListProblem` clean the path, reject escapes outside
  the root, match run files with `runFilePattern` (which includes `knowledge/index.md`,
  `knowledge/entities/*.md` and `knowledge/chunks/*.md`), and apply the same research-stage,
  run-ownership and non-readable-file restrictions as disk paths.
- A path that is not under the root stays on the disk branch and is checked against the
  working directory plus additional directories. Outside files remain readable; `../`
  escapes and sibling prefixes are rejected.
- The ACP read hook serves store bytes with `offset`/`limit` slicing and its write hook
  rejects virtual paths. `workflow_read` windows the same bytes and caps at 2000 lines;
  `workflow_grep` caps at 200 matches. `llm` read, ls, grep and find serve the mount; edit and
  write return `ErrMountReadOnly`.
- Native `read`, `write`, `edit`, `ls`, `grep` and `find` calls that resolve under
  `Store.Workspace()` are denied by the engine's `OnToolCall` gate with
  `workflow.ErrNativeVirtual`:
  `This is a workflow virtual file. Use workflow_read / workflow_ls / workflow_grep with the same path.`
  The agent file-system hooks deny virtual writes with `agent.ErrVirtualWrite`. bash cannot
  see virtual files by design.
- `endmin-cli workflow ls`, `workflow cat` and `workflow export` use the same `Rel`/`Contains` resolution,
  so an absolute path outside the root and a `..` key both fail before touching the store.
