# snry-agy

A headless Go core for running Antigravity's `agy` CLI inside an agent harness. Frontends drive it through an embeddable library API or a JSON-RPC stdio server; the core itself has no UI.

## Architecture

The harness owns one long-lived `agy acp` process per session and speaks ACP (JSON-RPC 2.0 over newline-delimited stdio) to it. ACP sessions map to MWP workflow stages, so permission requests, tool calls, cancellation and per-stage mode/model selection stay under harness control.

- `acp` — ACP transport, types, client handlers and process hosting. Standard library only.
- `agent` — per-session runtime: prompt lifecycle, event bus, permission policy chain, file access confinement.
- `workflow` — binding for the in-tree MWP engine: stage settings, stage policy, run lifecycle.
- `internal/mwp` — the MWP engine itself: `pipeline` (stage kernel), `engine` (tools, commands, transitions, handoff gate), `router` (model routing and the stage-output judge), `worker` (discovery, implementation, review), `llm` (in-process OpenAI-compatible worker), `workflow` (run store and contracts), `modelconfig`, `availability`, `inventory`, `skills`, `agyhost`, `ports`, `assets` and the `mwp` facade.
- `internal/{atomicfile,filelock,mcp}` — small shared primitives used by the engine.
- `core` — public embeddable API (runs, events, steering, follow-ups, permissions, extensions).
- `rpc` — JSON-RPC stdio server modelled on Pi's RPC mode.
- `cmd/snry-agy` — thin binary that serves the RPC API.

## Dependency direction

The module has no third-party dependencies: `go.mod` carries no `require` and no `replace`, and every package builds from the standard library plus this module's own packages. The MWP engine that used to be an external module now lives in `internal/mwp`, so the port is one-way in the sense that only `workflow` imports the facade while `acp`, `agent`, `core` and `rpc` do not.

Workflow stage contracts and run artifacts keep the `workflows/mwp` layout under the agent directory: `<agentDir>/workflows/mwp`. The contracts and the `agy` bundle are embedded from `internal/mwp/assets`.

## MWP pipeline

`internal/mwp/pipeline` is the kernel. A stage is an input string and one schema-validated output; the kernel knows nothing about models, sessions or transports and imports only the standard library.

- `pipeline.Output` carries the stage, the outcome and the markdown; `pipeline.Schema` names the output file, the byte cap, the required `##` headings and the allowed outcomes; `pipeline.Schema.Validate` is pure and returns `pipeline.Violation` values in a stable order (`empty`, `utf8`, `oversize`, `missing_heading`, `empty_section`, `outcome`, `transcript`).
- Verdicts are a closed set: `accept`, `revise`, `recover`, `halt`. Graphs route on the verdict and, for `accept`, on the stored outcome: `MainGraph` runs research → design → plan → execute, `ExecuteGraph` runs discover → implement → review with `changes` looping back to implement. `revise` repeats the stage and is capped at 2 revisions; `recover` restarts research; `halt` ends the run.
- `pipeline.Run` owns the run directory. `Accept` validates an output and writes it atomically to `<run>/NN_stage/output/<file>` with an `<file>.outcome` sidecar; `Load` re-validates; `Advance` refuses to move unless the previous output is present and still valid.

| Stage | Output file | Required headings | Outcomes |
|---|---|---|---|
| `research` | `01_research/output/research.md` | Findings, Evidence, Open questions | advance, done, blocked |
| `design` | `02_design/output/design.md` | Approach, Alternatives, Risks, Acceptance criteria | advance, blocked |
| `plan` | `03_plan/output/plan.md` | Steps, Verification, Risks | advance, blocked |
| `execute` | `04_execute/output/execution.md` | Changes, Checks, Deviations, Remaining risks | done, blocked |
| `discover` | `01_research/output/findings.md` | Findings, Paths | advance, blocked |
| `implement` | `04_execute/output/report.md` | Changes, Checks | done, blocked |
| `review` | `04_execute/output/review.md` | Verdict, Findings | approve, changes, blocked |
| `brief` | `00_brief/output/brief.md` | none | advance |

Every output is capped at 16 KiB, must be valid UTF-8 and must not be a tool transcript in place of prose.

## Executors

The kernel does not run models; three executors do.

- **agy over ACP (primary driver).** The primary model answers each stage prompt and finishes it with the `mwp_handoff` tool, whose `outcome` enum is built per call from the active stage's schema. The engine validates the handoff with `pipeline.Run.Accept`. A rejection returns a tool error with one line per violation and keeps the turn alive; after 5 in-turn rejections the handoff fails with `ErrHandoffBudget`. A valid handoff terminates the turn, and the engine applies the transition. A stage that ends without a valid handoff is re-opened with a fixed repair message naming the output file, its required headings and the allowed outcomes. The repair count is stored as a custom entry so it survives restarts; after 2 repairs the engine writes a synthetic `blocked` output and hands the run back to research, and a failed recovery research halts. Every transition (`/mwp-next`, an outcome advance, `mwp_start` on a later stage, a forward `mwp_control` jump) goes through `Run.Advance`; a forward jump first stores its brief as a `brief` output.
- **agy CLI subprocess workers.** Discovery, review and implementation can run as `agy --print --output-format stream-json` subprocesses through `worker.ExecRunner`. The prompt carries the stage contract: the markdown must hold the schema's sections and end with a final `OUTCOME: <outcome>` line. The stdout is parsed and validated against the same schema, with 2 repairs before the worker reports failure. Antigravity implementers (`antigravity/…`) always take this path; review in `--mode plan --sandbox` takes it when the selected model is not an in-process worker model.
- **In-process OpenAI-compatible workers (`internal/mwp/llm`).** Discovery, review and non-antigravity implementation run here. `llm.Client` posts to `{base}/chat/completions` with tools, `tool_choice` and `response_format`; the body cap is 8 MiB, 429 and 5xx retry 3 times with backoff, 401 and 403 fail at once with `ErrAuth`. `llm.Loop` runs the tool loop (read, ls, grep, find, edit, write, bash, default 50 turns) with paths confined by `internal/pathguard`, bash in its own process group killed on cancel or timeout, and 64 KiB of tool text. The gate is fail-closed: write, edit and bash are refused unless a `Gate` accepts the call, and a rejected call goes back to the model instead of aborting the loop. The loop ends with the `submit_output` tool, which is validated by `Schema.Validate` and repaired up to 2 times. The scout adds `scout_files`, `scout_search`, `scout_read` and `scout_skill` over `git`.

`ExecRunner` also runs git, `ssh`, `kubectl`, `agy usage` and the `agy` worker subprocesses.

## Classifier

`internal/mwp/router/judge.go` judges a saved stage output against the task. It takes the cheapest ranked model that is available and asks the host completion path for a strict `json_schema` `{verdict, reason ≤ 280}`. When the provider lacks structured output — a 400, 404 or 422 that mentions `response_format`, `json_schema` or tools — it retries once with a forced `submit_verdict` tool call, and it repairs an invalid reply up to 2 times. With no available model, or with the repairs exhausted, it returns `accept` with the reason `classifier unavailable` so a broken classifier can never block the run. Operator jumps skip the judge.

`revise` appends the judge's reason to the run notes and re-opens the same stage; `recover` routes to research; `halt` ends the run with a warning.

## Worker configuration

Non-driver models come from `<agentDir>/mwp-models.json`. The role lists are `scouts`, `implementers`, `reviewer`, `antigravity`, `compaction` and `preferences`, plus `maxTokens`, `presets`, `excludeProviders`, `router` and `skills`. The `providers` map overrides or adds a provider:

| Field | Meaning |
|---|---|
| `baseURL` | OpenAI-compatible root, no trailing path beyond `/v1`-style version |
| `apiKeyEnv` | Environment variable holding the key |
| `jsonSchema` | The provider supports `response_format` json_schema |
| `tools` | The provider supports tool calls |

Built-in base URLs: `openai` → `https://api.openai.com/v1`, `zai` → `https://api.z.ai/api/paas/v4`, `ollama-cloud` → `https://ollama.com/v1`, `opencode-go` → `https://opencode.ai/inference/go/v1`, `deepseek` → `https://api.deepseek.com/v1`, `openrouter` → `https://openrouter.ai/api/v1`.

A key is resolved in this order: the provider's `apiKeyEnv`, then `<PROVIDER>_API_KEY` (upper-cased, non-alphanumerics replaced with `_`), then `<agentDir>/keys/<provider>`, which must be a regular file with mode 0600.

## Workflow binding

`workflow` implements the MWP host contract (`mwp.Host`, declared in `internal/mwp/ports`) on top of an `agent.Runtime`. The engine owns the flow: it creates a fresh ACP session per stage with an `mwp-stage` marker, sends the stage kickoff as a prompt, and drives transitions through `/mwp-next`. Nothing outside the engine can start a prompt.

- Every ACP session advertises the harness MCP bridge as `mwp`. The bridge listens on a private unix socket, requires the token from `SNRY_AGY_BRIDGE_TOKEN` first, and exposes only the engine tools that are active in the current stage.
- `mwp_handoff` and `mwp_start` end the current turn: the bridge cancels the ACP turn and the driver applies the engine transition when the turn settles. A handoff is only accepted when the stage schema accepts it.
- The engine reports `output_rejected` (`stage`, `violations`), `output_accepted` (`stage`, `path`, `outcome`) and `verdict` (`stage`, `verdict`, `reason`) through the host, and `workflow` re-emits them as workflow events.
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

Agent event types: `turn_start`, `turn_end`, `message_chunk`, `thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `mode_update`, `usage`, `permission_request`, `permission_resolved`, `error`, `session_update`. Workflow event types add `stage_update`, `session_start`, `model_update`, `effort_update`, `tools_update`, `policy_violation`, `ui_notify`, `ui_status`, `ui_widget`, `ui_request`, `bridge_reject`, `output_rejected`, `output_accepted` and `verdict`.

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
