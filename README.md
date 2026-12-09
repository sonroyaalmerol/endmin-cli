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
