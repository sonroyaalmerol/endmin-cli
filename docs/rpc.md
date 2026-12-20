# JSON-RPC over stdio

`endmin --rpc` reads and writes JSONL on stdio: one complete JSON object per `\n`-terminated line. It is a frontend of the [daemon](daemon.md), like the terminal and web UIs, and starts one when none runs: its runs show in every frontend. When stdin ends, the runs it started close and stay saved, so any frontend can resume them. stdout carries only protocol records, logs go to stderr, and every command accepts an optional `id` that the response repeats.

| Command | Fields | Data |
|---|---|---|
| `start_run` | `text` or `message`, `images?`, `files?`, `cwd?`, `addDirs?`, `model?`, `effort?`, `workflowType?` | `{runId}` |
| `abort` | `runId` | `{runId}` |
| `steer` | `runId`, `message`, optional `images` and `files` | `{runId}` |
| `follow_up` | `runId`, `message`, optional `images` and `files` | `{runId}` |
| `clear_queue` | `runId` | `{steering, followUp}` |
| `set_steering_mode` | `runId`, `mode` | `{runId}` |
| `set_follow_up_mode` | `runId`, `mode` | `{runId}` |
| `permission_response` | `runId`, `requestId`, `optionId?` | `{runId}` |
| `ui_response` | `runId`, `id` or `requestId`, `value?`, `ok?` | `{runId}` |
| `get_state` | `runId?` | one state, or `{runs}` for all |
| `get_runs` | none | `{runs}` |
| `set_model` | `runId`, `model` | `{runId}` |
| `set_effort` | `runId`, `effort` | `{runId}` |
| `get_models` | none | `{models}` |
| `close_run` | `runId` | `{runId}` |
| `shutdown` | none | `{status}` |

`workflowType` on `start_run` is optional. `interactive: true` says the client answers `ui_request` events with `ui_response`; without it every question, change approval and secret prompt is refused at once. An empty value starts the conversation in home, which hands work to a workflow itself; a named workflow starts at once with the message as its task, and the conversation goes to home when it ends.

A `session_status` event carries the session's status whenever it changes: `busy`, `waitingForUser`, `doing`, `lastSign`, `usage` (`context` and `window` of the last request, `input` and `output` for the whole session, and `estimated` while part of it is counted from streamed text) `cache` (`expiresAt`, and `cold` once it expired while the session was idle), `workflow` and `stage` of the run in front, `stack`, home and the workflows called on top of it as `{workflow, title, runId}` with the one in front last (absent while home is alone), and `leases`, how many leases the harness keeps. A `workflow_update` event carries the workflow in front as `name` and `title`, with the same `stack`. Every frontend shows this one status; the raw `usage` and `cache_state` events are the agent's own and are not added up. A `ui_resolved` event with the `requestId` takes a `ui_request` back that needs no answer any more. A `ui_request` with `sensitive: true` shows a secret, such as a password the harness made: show it, and keep nothing of it once it is answered. `away` on `start_run` starts the session with `/afk` on: `on`, or the risk the model may agree to (`low`, `medium`, `high`, `extreme`).

The settings commands `get_config`, `set_config`, `unset_config`, `set_secret`, `delete_secret`, `get_model_config` and `set_model_config` work the same way. `prompt` is rejected with `success:false` because there is no raw-prompt path. Malformed JSON yields a `parse` error response without an id and the server keeps serving; EOF on stdin closes all runs and exits.

```json
{"id":"1","type":"response","command":"start_run","success":true,"data":{"runId":"…"}}
{"type":"response","command":"parse","success":false,"error":"Failed to parse command: …"}
{"type":"turn_start","runId":"…","time":"…","data":{…}}
```

Event records are `core.Event` with `runId` on every one. See `core` and `rpc` for the full list of agent and workflow event types.

`images` is `[{mediaType, data}]` with base64 data. `files` is `[{label, path}]` for files on this machine, or `[{label, name, content}]`; the agent gets a reference and reads what it needs.

## As a Go library

`core.New` owns configuration. `WithModel` sets the default `provider/id` model and `WithProvider` adds a provider for this process only. `WithoutAntigravity` and `WithoutACP` remove those transports; no option selects a transport, because the model's provider decides it. `StartRun` spawns one long-lived primary agent per run, builds the workflow host and merges agent and workflow events into one `Event` stream.

`Run` exposes `Events`/`Subscribe`, `Steer`, `FollowUp`, `Abort`, `RespondPermission`, `RespondUI`, `SetModel`, `SetEffort`, `State` and `Close`. `Core` exposes `StartRun`, `Run`, `Runs`, `Models` and `Close`. `Extension` (with the optional `PolicyExtension`) contributes event hooks and permission policies. There is no method that sends a raw prompt.
