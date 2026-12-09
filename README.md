# snry-agy

A headless Go core for running Antigravity's `agy` CLI inside an agent harness. Frontends drive it through an embeddable library API or a JSON-RPC stdio server; the core itself has no UI.

## Architecture

The harness owns one long-lived `agy acp` process per session and speaks ACP (JSON-RPC 2.0 over newline-delimited stdio) to it. ACP sessions map to MWP workflow stages, so permission requests, tool calls, cancellation and per-stage mode/model selection stay under harness control.

- `acp` — ACP transport, types, client handlers and process hosting. Standard library only.
- `agent` — per-session runtime: prompt lifecycle, event bus, permission policy chain, file access confinement.
- `workflow` — binding for the MWP engine from `snry-ai-logic`: stage settings, stage policy, run lifecycle.
- `core` — public embeddable API (runs, events, steering, follow-ups, permissions, extensions).
- `rpc` — JSON-RPC stdio server modelled on Pi's RPC mode.
- `cmd/snry-agy` — thin binary that serves the RPC API.

## Dependency direction

`snry-agy` depends on `github.com/sonroyaalmerol/snry-ai-logic` (the MWP Go core) through its public `mwp` facade package. Only `workflow` imports that module directly; `acp`, `agent`, `core` and `rpc` do not. The dependency is one-way: `snry-ai-logic` never imports `snry-agy`.

The `go.mod` `replace` directive points at `../snry-ai-logic` and exists for local development only. Released builds should resolve a published version instead.

Workflow stage contracts and run artifacts keep the layout from `snry-ai-logic`: `<agentDir>/workflows/mwp`.

## Workflow binding

`workflow` implements the MWP host contract (`mwp.Host`) from `snry-ai-logic` on top of an `agent.Runtime`. The engine owns the flow: it creates a fresh ACP session per stage with an `mwp-stage` marker, sends the stage kickoff as a prompt, and drives transitions through `/mwp-next`. Nothing outside the engine can start a prompt.

- Every ACP session advertises the harness MCP bridge as `mwp`. The bridge listens on a private unix socket, requires the token from `SNRY_AGY_BRIDGE_TOKEN` first, and exposes only the engine tools that are active in the current stage.
- `mwp_handoff` and `mwp_start` end the current turn: the bridge cancels the ACP turn and the driver applies the engine transition when the turn settles.
- Stage modes come from the marker: `plan` for Research, Design and Plan, `default` for Execute and for ad-hoc turns without a live stage.
- `StagePolicy` gates every ACP permission request: tools inactive in the stage are rejected, writes are rejected outside Execute, paths outside the working directory (plus the agent directory) are rejected, and the engine's own `OnToolCall` gate is applied before deferring to frontend policies.

`agy acp` has no mid-turn steer, so operator text with `deliverAs: "steer"` is queued at the front and delivered once the current turn settles, while follow-ups are queued at the back. Commands (`/mwp`, `/mwp-begin`, `/mwp-next`, …) are intercepted by the driver and never reach `agy` as prompts.

The tool guard only acts on executing calls (`in_progress`/`completed`) that never passed through a permission request. Calls that target the `mwp` bridge are left to the bridge handler. After a guarded cancel the driver queues a governance notice at the front so the stage continues, and stops re-prompting after three consecutive notices.

## Library API

`core.New` owns configuration. `StartRun` spawns one long-lived `agy acp` process per run, builds the workflow host and merges agent and workflow events into one `Event` stream, ordered per source. `Run` exposes `Events`/`Subscribe`, `Steer`, `FollowUp`, `Abort`, `RespondPermission`, `RespondUI`, `SetModel`, `SetEffort`, `State` and `Close`. `Core` exposes `Run`, `Runs`, `Models` and `Close`. There is no method that sends a raw prompt.

Permission decisions follow a chain: the stage policy first, then extension policies, then the `WithPolicy` policy, then the frontend through `RespondPermission`. `Extension` (and the optional `PolicyExtension`) contribute event hooks and policies. Prompt rewriting is not offered because the engine owns prompt text.
