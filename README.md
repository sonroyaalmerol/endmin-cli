# snry-agy

A headless Go core for running Antigravity's `agy` CLI inside an agent harness. Frontends drive it through an embeddable library API or a JSON-RPC stdio server; the core itself has no UI.

## Architecture

The harness owns one long-lived `agy acp` process per session and speaks ACP (JSON-RPC 2.0 over newline-delimited stdio) to it. ACP sessions map to MWP workflow stages, so permission requests, tool calls, cancellation and per-stage mode/model selection stay under harness control.

- `acp` — ACP transport, types, client handlers and process hosting. Standard library only.
- `agent` — per-session runtime: prompt lifecycle, event bus, permission policy chain, file access confinement.
- `workflow` — binding for the in-tree MWP engine: stage settings, stage policy, run lifecycle.
- `internal/mwp` — the MWP engine itself: `engine` (tools, commands, transitions), `router` (model routing), `worker` (discovery, implementation, review), `workflow` (run store and contracts), `modelconfig`, `availability`, `inventory`, `skills`, `agyhost`, `ports` and the `mwp` facade.
- `internal/{atomicfile,filelock,mcp}` — small shared primitives used by the engine.
- `core` — public embeddable API (runs, events, steering, follow-ups, permissions, extensions).
- `rpc` — JSON-RPC stdio server modelled on Pi's RPC mode.
- `cmd/snry-agy` — thin binary that serves the RPC API.

## Dependency direction

The module has no third-party dependencies: `go.mod` carries no `require` and no `replace`, and every package builds from the standard library plus this module's own packages. The MWP engine that used to be an external module now lives in `internal/mwp`, so the port is one-way in the sense that only `workflow` imports the facade while `acp`, `agent`, `core` and `rpc` do not.

Workflow stage contracts and run artifacts keep the `workflows/mwp` layout under the agent directory: `<agentDir>/workflows/mwp`. The contracts and the `agy` bundle are embedded from `internal/mwp/assets`.

## Workflow binding

`workflow` implements the MWP host contract (`mwp.Host`, declared in `internal/mwp/ports`) on top of an `agent.Runtime`. The engine owns the flow: it creates a fresh ACP session per stage with an `mwp-stage` marker, sends the stage kickoff as a prompt, and drives transitions through `/mwp-next`. Nothing outside the engine can start a prompt.

- Every ACP session advertises the harness MCP bridge as `mwp`. The bridge listens on a private unix socket, requires the token from `SNRY_AGY_BRIDGE_TOKEN` first, and exposes only the engine tools that are active in the current stage.
- `mwp_handoff` and `mwp_start` end the current turn: the bridge cancels the ACP turn and the driver applies the engine transition when the turn settles.
- Stage modes come from the marker: `plan` for Research, Design and Plan, `default` for Execute and for ad-hoc turns without a live stage.
- `StagePolicy` gates every ACP permission request: tools inactive in the stage are rejected, writes are rejected outside Execute, paths outside the working directory (plus the agent directory) are rejected, and the engine's own `OnToolCall` gate is applied before deferring to frontend policies.

`agy acp` has no mid-turn steer, so operator text with `deliverAs: "steer"` is queued at the front and delivered once the current turn settles, while follow-ups are queued at the back. Commands (`/mwp`, `/mwp-begin`, `/mwp-next`, …) are intercepted by the driver and never reach `agy` as prompts.

The tool guard only acts on executing calls (`in_progress`/`completed`) that never passed through a permission request. Calls that target the `mwp` bridge are left to the bridge handler. After a guarded cancel the driver queues a governance notice at the front so the stage continues, and stops re-prompting after three consecutive notices.

## RPC mode

`snry-agy` with no subcommand serves JSONL on stdio: one complete JSON object per `\n`-terminated line. stdout carries only protocol records; logs go to stderr. Every command accepts an optional `id` that the response repeats, and each command runs concurrently except `shutdown`.

Commands:

| Command | Fields | Data |
|---|---|---|
| `start_run` | `text` or `message`, `cwd?`, `addDirs?`, `model?`, `effort?` | `{runId}` |
| `abort` | `runId` | `{runId}` |
| `steer` | `runId`, `message` | `{runId}` |
| `follow_up` | `runId`, `message` | `{runId}` |
| `permission_response` | `runId`, `requestId`, `optionId?` | `{runId}` |
| `ui_response` | `runId`, `id` or `requestId`, `value?`, `ok?` | `{runId}` |
| `get_state` | `runId?` | one state, or `{runs}` for all |
| `get_runs` | – | `{runs}` |
| `set_model` | `runId`, `model` | `{runId}` |
| `set_effort` | `runId`, `effort` | `{runId}` |
| `get_models` | – | `{models}` |
| `close_run` | `runId` | `{runId}` |
| `shutdown` | – | `{status}` |

`prompt` is rejected with `success:false`: there is no raw-prompt path. Malformed JSON yields a `parse` error response without an id and the server keeps serving. EOF on stdin closes all runs and exits.

Responses:

```json
{"id":"1","type":"response","command":"start_run","success":true,"data":{"runId":"…"}}
{"type":"response","command":"parse","success":false,"error":"Failed to parse command: …"}
```

Events are the `core.Event` shape, with `runId` on every record:

```json
{"type":"turn_start","runId":"…","time":"…","data":{…}}
```

Agent event types: `turn_start`, `turn_end`, `message_chunk`, `thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `mode_update`, `usage`, `permission_request`, `permission_resolved`, `error`, `session_update`. Workflow event types add `stage_update`, `session_start`, `model_update`, `effort_update`, `tools_update`, `policy_violation`, `ui_notify`, `ui_status`, `ui_widget`, `ui_request` and `bridge_reject`.

`cmd/snry-agy mcp-bridge --socket <path>` is the bridge helper the workflow host advertises to `agy`; the token comes from `SNRY_AGY_BRIDGE_TOKEN`. `cmd/snry-agy version` prints the build version.

## Governance

- Prompts originate only from the MWP engine. Frontends can start runs, steer, follow up, abort and answer permissions, but cannot inject prompt text.
- `steer` and `follow_up` route through the engine's operator-input API. Because `agy acp` has no mid-turn steer, steering is queued at the front and delivered when the current turn settles; follow-ups are queued at the back.
- `abort` sends ACP `session/cancel`, resolves pending permissions as cancelled and waits for `stopReason:"cancelled"` (then kills the process if the cancel grace expires).
- Permission chain order: `StagePolicy` → extension policies → `WithPolicy` → frontend `RespondPermission`. A frontend that does not answer within the permission timeout is treated as a reject; cancellation always wins.
- `StagePolicy` rejects writes, deletes, moves and command execution outside Execute, rejects tools inactive in the stage, rejects paths outside the working directory plus additional directories, and applies the engine's own tool gate first.
- The tool guard cancels turns whose executing tool calls bypassed a permission request, queues one governance notice, and stops re-prompting after three consecutive violations.

## End-to-end test

The real-`agy` test is opt-in and skipped by default:

```
SNRY_AGY_E2E=1 go test ./e2e -run TestAgyResearchTurn -v
```

It builds `cmd/snry-agy`, creates a temporary git repository, starts a run and waits up to five minutes for the first Research `turn_end`. It consumes real `agy` quota, so do not run it in CI without a dedicated account.

## Known risk

Gate G2 is still open: no live `session/request_permission` was observed because the test account had no model quota. The permission request and response shapes, and the permission option kinds, follow the public ACP v1 schema and are exercised against the scripted fake agent in tests. The first live run with quota should re-check the wire shape (`docs/ref/agy-acp.md`, `/tmp/acpprobe`) and adjust `acp/types.go` and the fake if agy differs.

## Library API

`core.New` owns configuration. `StartRun` spawns one long-lived `agy acp` process per run, builds the workflow host and merges agent and workflow events into one `Event` stream, ordered per source. `Run` exposes `Events`/`Subscribe`, `Steer`, `FollowUp`, `Abort`, `RespondPermission`, `RespondUI`, `SetModel`, `SetEffort`, `State` and `Close`. `Core` exposes `Run`, `Runs`, `Models` and `Close`. There is no method that sends a raw prompt.

Permission decisions follow a chain: the stage policy first, then extension policies, then the `WithPolicy` policy, then the frontend through `RespondPermission`. `Extension` (and the optional `PolicyExtension`) contribute event hooks and policies. Prompt rewriting is not offered because the engine owns prompt text.
