# Ground truth: Pi RPC mode (reference for the snry-agy stdio API)

Source: `/home/rex/.pi/agent/install/releases/1.9.0/node_modules/@earendil-works/pi-coding-agent/docs/{rpc,rpc-commands,json}.md`
plus the Pi adapter in `~/snry-ai-logic/adapters/pi/index.ts` for how a client drives it.

## 1. Framing

- Strict **JSONL**: one complete JSON object per record, terminated by `\n`.
- Read stdout as a byte/UTF-8 stream and split **only** on `\n`; strip an optional preceding
  `\r` to accept CRLF. Unicode line/paragraph separators (`U+2028`, `U+2029`) are valid
  inside JSON strings and are **not** record boundaries (Node's `readline` is unsuitable).
- Read stdout continuously (a stalled reader stalls the process); honour backpressure on
  writes.
- stdout is reserved for protocol records. Diagnostics and logs go to **stderr**.
- Start with `pi --mode rpc --no-session` (`--provider`, `--model`, `--session-dir`, etc.
  still apply). `@file` prompt arguments are rejected in RPC mode.

## 2. Record families

| Direction | Record | Purpose |
|---|---|---|
| stdin | Command | prompt, inspect state, change configuration, manage the session |
| stdout | `response` | one per command: success + command data, or error |
| stdout | session event | streaming run/message/tool/queue/compaction/retry activity |
| both | extension UI record | extension dialogs/notifications |

Every command accepts an optional string `id`; the response repeats it:

```json
{"id":"req-1","type":"get_state"}
{"id":"req-1","type":"response","command":"get_state","success":true,"data":{"…":"…"}}
```

Command handling is asynchronous, so correlate by `id`, not by order. Session events carry
no command id (except `bash_execution_update`, which repeats the `bash` command's id).

## 3. Command names (stdin)

Prompting: `prompt`, `steer`, `follow_up`, `abort`, `clear_queue`, `new_session`.
State: `get_state`, `get_messages`, `get_session_stats`, `get_last_assistant_text`,
`get_entries`, `get_tree`, `get_commands`.
Models/thinking: `set_model`, `cycle_model`, `get_available_models`, `set_thinking_level`,
`cycle_thinking_level`, `get_available_thinking_levels`.
Modes: `set_steering_mode`, `set_follow_up_mode`, `set_auto_compaction`, `set_auto_retry`,
`abort_retry`.
Compaction/export: `compact`, `export_html`.
Sessions: `switch_session`, `fork`, `clone`, `get_fork_messages`, `set_session_name`.
Shell: `bash`, `abort_bash`.
Extension UI: `extension_ui_response`.

Response shape:

```json
{"type":"response","command":"<name>","success":true,"data":{…}}
{"id":"req-3","type":"response","command":"set_model","success":false,"error":"Model not found: invalid/model"}
{"type":"response","command":"parse","success":false,"error":"Failed to parse command: Unexpected token …"}
```

Malformed JSON produces a `parse` response **without** an id; the process keeps running.
`success:true` only means the command was accepted/queued/handled, not that model work
finished.

Prompt-specific:

```json
{"id":"req-1","type":"prompt","message":"Hello","images":[{"type":"image","data":"…","mimeType":"image/png"}],"streamingBehavior":"steer"|"followUp"}
→ {"id":"req-1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}
```

`disposition` is `started` | `queued` | `handled`. `steer` and `follow_up` are separate
commands for the two queue semantics, and answer with `{"disposition":"queued"}`.
`abort` aborts and waits for idle before responding. `clear_queue` returns the removed
`{steering[], followUp[]}` text.

## 4. Event stream (stdout)

No session header in RPC mode (JSON mode emits one); use `get_state` for the session id.

Basic run:

```json
{"type":"agent_start"}
{"type":"turn_start"}
{"type":"message_start","message":{"role":"user","content":"…","timestamp":1733234401000}}
{"type":"message_end","message":{…}}
{"type":"message_start","message":{"role":"assistant","content":[],"stopReason":"pending"}}
{"type":"message_update","usage":{…},"assistantMessageEvent":{"type":"text_delta","contentIndex":0,"delta":"Hello"}}
{"type":"message_end","message":{…}}
{"type":"turn_end","message":{…},"toolResults":[]}
{"type":"agent_end","messages":[…],"willRetry":false}
{"type":"agent_settled","aborted":false}
```

| Event | Fields | Meaning |
|---|---|---|
| `agent_start` | – | a low-level agent run started |
| `agent_end` | `messages`, `willRetry` | that run ended (retry/steer/follow-up/compaction may still follow) |
| `agent_settled` | `aborted` | no automatic continuation left |
| `turn_start` | – | one assistant turn started |
| `turn_end` | `message`, `toolResults` | one assistant response + its tool calls/results finished |
| `message_start` / `message_end` | `message` | message begins / completes (authoritative) |
| `message_update` | `usage`, `assistantMessageEvent` | delta-only streaming update |
| `tool_execution_start` | `toolCallId`, `toolName`, `args` | tool began |
| `tool_execution_update` | `toolCallId`, `toolName`, `args`, `partialResult` | partial result |
| `tool_execution_end` | `toolCallId`, `toolName`, `result`, `isError`, `durationMs?` | tool finished |
| `queue_update` | `steering`, `followUp` | pending queue changed (full lists) |
| `entry_appended` | `entry` | extension appended a custom session entry |
| `session_info_changed` | `name` | display name changed |
| `thinking_level_changed` | `level` | active thinking level changed |
| `compaction_start` / `compaction_end` | `reason`; `result`, `aborted`, `willRetry`, `errorMessage?` | compaction lifecycle |
| `auto_retry_start` / `auto_retry_end` | `attempt`, `maxAttempts`, `delayMs`, `errorMessage`; `success`, `attempt`, `finalError?` | assistant-turn retry |
| `summarization_retry_scheduled` / `_attempt_start` / `_finished` | `attempt`, `maxAttempts`, `delayMs`, `errorMessage`; `source`, `reason` | compaction/branch-summary retry |
| `bash_execution_update` (RPC only) | `id?`, `delta` | streamed `bash` output |
| `extension_error` (RPC only) | `extensionPath`, `event`, `error` | an extension handler threw |

`message_update.assistantMessageEvent`:

| Type | Extra fields |
|---|---|
| `start` | – |
| `text_start` / `text_end` | `contentIndex`; `text_end` also `content` |
| `text_delta` | `contentIndex`, `delta` |
| `thinking_start` / `thinking_end` | `contentIndex`; `thinking_end` also `content` |
| `thinking_delta` | `contentIndex`, `delta` |
| `toolcall_start` | `contentIndex`, `id`, `toolName` |
| `toolcall_delta` | `contentIndex`, `delta` |
| `toolcall_end` | `contentIndex`, `toolCall` |
| `done` / `error` | `reason`, `message` / `reason`, `error` |

Wire deltas are delta-only (no cumulative `partial`); replace reconstructed data at
`text_end`/`thinking_end`/`toolcall_end` and replace the whole message at `message_end`.

## 5. Run lifecycle rules worth copying

- Subscribe before sending a prompt; wait for `agent_settled`, not just `agent_end`, when
  the client needs "Pi will not continue automatically".
- A prompt response means "accepted", never "finished"; failures after acceptance appear in
  the event stream, never as a second response for the same id.
- Steering is delivered after the current assistant turn's tool calls, before the next LLM
  call; follow-ups only once the agent stops.
- `abort` waits for idle; queued messages survive it unless `clear_queue` ran first.

## 6. Shutdown

Close stdin for an orderly shutdown (or SIGTERM/SIGHUP). Pi disposes the runtime and waits
for pending work; a second signal exits immediately. Closing stdin and sending SIGTERM
together is safe. Clients still handle unexpected exits and stderr.

## 7. Mapping to snry-agy

snry-agy reuses Pi's envelopes and names where they overlap (`id`, `type`, `response`,
`command`, `success`, `data`, `error`, `start_run`/`abort`/`steer`/`follow_up`/
`permission_response`/`get_state`/`get_runs`/`set_model`/`get_models`/`close_run`/
`shutdown`), keeps `runId` on every event, and mirrors:

- one mutex-guarded encoder for stdout; one goroutine per command except `shutdown`;
- `steer` = engine `OnInput` with `DeliverAs:"steer"`, `follow_up` = the same routed after the
  turn; neither is a raw prompt;
- `abort` = ACP `session/cancel` (notification) + wait for `stopReason:"cancelled"`, then a
  `turn_end` event with `cancelled`;
- `permission_response` = ACP `session/request_permission` reply, validated against the
  offered option ids;
- malformed JSON → a `parse`-style error response without exiting;
- events keep Pi-style `type` names where they exist (`turn_start`, `turn_end`,
  `message_update`/`message_chunk`, `tool_execution_start/update/end`) and add
  snry-agy-specific ones (`permission_request`, `permission_resolved`, `stage_start`,
  `stage_end`).
