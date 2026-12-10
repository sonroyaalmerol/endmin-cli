# Ground truth: `agy acp` (Antigravity ACP stdio server)

Probed on 2026-12-09 against the installed binary. All probes ran outside the repository
(`/tmp/acpprobe`, its own `go` module) and never write into `/home/rex/snry-agy`.

## 1. CLI facts

```
$ command -v agy
/usr/sbin/agy
$ agy --version
1.5.22
$ agy acp --help
Usage: agy acp [flags]

Start the Agent Client Protocol (ACP) stdio server

Flags:
  --add-dir                         Add a directory to the workspace (repeatable) (default [])
  --agent                           Agent for the ACP session
  --app-data-dir                    Path where application data is stored (default antigravity-cli)
  --app_data_dir                    Path where application data is stored (default antigravity-cli)
  --cli_dir_name                    Subdirectory under app_data_dir for CLI settings and logs
  --cli_log_file                    Override ACP log file path
  --cloud_code_endpoint             CCPA API URL (default https://daily-cloudcode-pa.googleapis.com)
  --dangerously-skip-permissions    Auto-approve all tool permission requests
  --disable-telemetry               If true, disable telemetry
  --disable_telemetry               If true, disable telemetry
  --gemini-dir                      Path where Gemini files are stored (default .gemini)
  --gemini_dir                      Path where Gemini files are stored (default .gemini)
  -h                                Show help
  --help                            Show help
  --ide-mcp-port                    Port for host IDE tools MCP server (requires 'nc' in $PATH) (default 0)
  --ide_mcp_port                    Port for host IDE tools MCP server (requires 'nc' in $PATH) (default 0)
  --include-default-customizations  Include default customizations (default true)
  --is_google3_workspace            Whether running in Google environment
  --is_google_internal              Deprecated: use is_google3_workspace
  --log-file                        Override ACP log file path
  --login                           Log in with Google interactively, then exit (ACP terminal auth)
  --override_user_agent_name        Override user agent name for HTTP requests
  --process-per-session             Serve each session from an isolated worker process
  --sandbox                         Run in a sandbox with terminal restrictions enabled
  --stdio                           Use stdio JSON-RPC transport (default)
  --use_stubby_auth                 Use LOAS auth
  --worker                          Serve a single session for an ACP front process (internal)
```

Critical: **`agy acp` accepts no `--model`, `--effort` or `--mode`.** The top-level CLI has
them (`agy --help` lists `--model`, `--effort low|medium|high|xhigh|max`,
`--mode accept-edits|auto|plan`, `--add-dir`, `--settings`, `--conversation/--continue`,
`--dangerously-skip-permissions`, `--sandbox`, `--print`, `--output-format`,
`--input-format`, `--print-timeout`), but the `acp` subcommand rejects them:

```
$ agy acp --mode plan
Error: flags provided but not defined: -mode
```

Model, effort and mode must be applied **on the session** after `session/new`
(`session/set_mode`, `session/set_model`, `session/set_config_option`). `--add-dir`,
`--sandbox`, `--agent`, `--process-per-session` are the only per-process knobs that make
sense for ACP.

`agy models` (also the source of `availability.AgyModels`) prints `id<TAB>name` pairs:

```
gemini-4-neon-high	Gemini 4 Neon (High)
gemini-4-neon-xhigh	Gemini 4 Neon (XHigh)
gemini-4-neon-medium	Gemini 4 Neon (Medium)
gemini-4-neon-low	Gemini 4 Neon (Low)
gemini-4-carbon-{medium,high,low}
gemini-4-hydrogen-{high,xhigh,medium,low}
gemini-pro-orchestrator-neon / gemini-pro-orchestrator / gemini-pro-orchestrator-argon
claude-opus-5-5-{low,medium,high}
claude-sonnet-5-5-{low,medium,high}
```

Other subcommands: `acp`, `agent`, `agents`, `changelog`, `conversations`, `help`,
`install`, `mcp`, `mic-serve`, `models`, `plugin`, `plugins`, `remote-control`, `update`,
`usage`.

## 2. Transport

- stdio, newline-delimited JSON, JSON-RPC 2.0 (`{"jsonrpc":"2.0",…}` + `\n`). No
  `Content-Length` framing.
- `protocolVersion: 1` in `initialize`; agy answers `1`.
- One `agy acp` process can host many sessions (`session/new` returns a fresh
  `sessionId`); `--process-per-session` makes each session a worker process, and `--worker`
  is the internal per-session mode.
- JSON-RPC error codes observed: `-32602` invalid params (`"Unknown mode: nonsense"`).
  agy's binaries also reference `-32002` (unknown session on `session/load`/`resume`) and
  `-32603`.

## 3. Transcript

Trimmed, with long option/mode/command lists elided (`… N more`); no secrets appear in the
protocol stream. Full probe source: `/tmp/acpprobe/main.go`; logs `/tmp/acp-*.log`.

```
DIR /tmp/acpdir-306679192 ARGS [acp] PID 711686
SEND {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientCapabilities":{"fs":{"readTextFile":true,"writeTextFile":true},"terminal":false},"protocolVersion":1}}
RECV {"jsonrpc":"2.0","result":{"protocolVersion":1,
  "agentCapabilities":{
    "loadSession":true,"load_session":true,
    "promptCapabilities":{"image":true,"audio":false,"embeddedContext":true},
    "sessionCapabilities":{"resume":{},"close":{},"load":{},"list":{},"additionalDirectories":{}},
    "session_capabilities":{"resume":{},"close":{},"load":{},"list":{},"additionalDirectories":{}},
    "auth":{"logout":{}},
    "_meta":{"antigravity":{"tier":true,"systemPrompt":{"append":true}}}},
  "agentInfo":{"name":"Antigravity ACP Server","version":"1.5.22"},
  "authMethods":[
    {"id":"oauth-personal","name":"Log in with Google","description":"Log in with your Google account"},
    {"id":"oauth-business","name":"Log in with Gemini Enterprise",…},
    {"id":"gemini-api-key","name":"Gemini API key",…},
    {"id":"agent-platform","name":"Gemini Enterprise Agent Platform",…}]},"id":1}

SEND {"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/tmp/acpdir-306679192","mcpServers":[]}}
RECV {"jsonrpc":"2.0","result":{
  "sessionId":"3f2fd07e-c1d2-4e30-b65c-d758c0374a9a",
  "models":{"availableModels":[
      {"modelId":"gemini-4-neon-high","name":"Gemini 4 Neon (High)"},
      {"modelId":"gemini-4-neon-xhigh","name":"Gemini 4 Neon (XHigh)"}, "… 18 more"],
    "currentModelId":"gemini-4-neon-high"},
  "modes":{"currentModeId":"default","availableModes":[
      {"id":"default","name":"Default","description":"Ask before edits and commands, per your permission settings."},
      {"id":"accept-edits","name":"Accept edits","description":"Approve file edits in the workspace without asking."},
      {"id":"plan","name":"Plan","description":"Plan carefully before executing a task."}]},
  "configOptions":[
    {"id":"model","name":"Model","category":"model","type":"select","currentValue":"gemini-4-neon","options":[… 8 more]},
    {"id":"thought_level","name":"Thinking Level","category":"thought_level","type":"select","currentValue":"high",
     "options":[{"value":"low"},{"value":"medium"},{"value":"high"},{"value":"xhigh","name":"Extra"}]},
    {"id":"mode","name":"Mode","category":"mode","type":"select","currentValue":"default","options":[… 3 more]}],
  "_meta":{"antigravity":{"tier":{"name":"Google AI Pro","id":"g1-pro-tier","upgradeUri":"https://antigravity.google/g1-upgrade"}}},
  }, "id":2}

SEND {"jsonrpc":"2.0","id":3,"method":"session/set_mode","params":{"modeId":"default","sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","result":{},"id":3}

SEND {"jsonrpc":"2.0","id":4,"method":"session/prompt","params":{"sessionId":"3f2f…4a9a",
  "prompt":[{"type":"text","text":"Create a file named a.txt in the current directory containing the word hi, using a shell command."}]}}
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"available_commands_update","availableCommands":[
    {"name":"goal",…},{"name":"compact",…},"… 17 more"]}}}
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"usage_update","used":0,"size":1048576}}}
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text",
    "text":"\n⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 72h32m27s.\n"}}}}
RECV {"jsonrpc":"2.0","result":{"stopReason":"end_turn"},"id":4}
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"session_info_update","title":"Create File With Shell Command"}}}

SEND {"jsonrpc":"2.0","id":5,"method":"session/set_mode","params":{"modeId":"plan","sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","result":{},"id":5}
SEND {"jsonrpc":"2.0","id":6,"method":"session/set_model","params":{"modelId":"gemini-4-neon-low","sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"current_mode_update","currentModeId":"plan"}}}
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"config_option_update","configOptions":[
    {"id":"model","currentValue":"gemini-4-neon","options":[… 8 more]},
    {"id":"thought_level","currentValue":"low",…},
    {"id":"mode","currentValue":"plan",…}]}}}
RECV {"jsonrpc":"2.0","result":{},"id":6}

SEND {"jsonrpc":"2.0","id":7,"method":"session/set_config_option","params":{"configId":"thought_level","value":"medium","sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","result":{"configOptions":[…thought_level medium…]},"id":7}
SEND {"jsonrpc":"2.0","id":8,"method":"session/set_config_option","params":{"configId":"model","value":"gemini-4-carbon","sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","result":{"configOptions":[…model gemini-4-carbon, thought_level options now low|medium|high…]},"id":8}
SEND {"jsonrpc":"2.0","id":9,"method":"session/set_config_option","params":{"configId":"mode","value":"nonsense","sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","error":{"code":-32602,"message":"Unknown mode: nonsense"},"id":9}

SEND {"jsonrpc":"2.0","id":10,"method":"session/prompt","params":{"sessionId":"3f2f…4a9a",
  "prompt":[{"type":"text","text":"Reply with exactly: done"}]}}
RECV … config_option_update / available_commands_update …
RECV {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"3f2f…4a9a",
  "update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"\n⚠ Individual quota reached. …\n"}}}}
RECV {"jsonrpc":"2.0","result":{"stopReason":"end_turn"},"id":10}

SEND {"jsonrpc":"2.0","id":11,"method":"session/close","params":{"sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","result":{},"id":11}
EXIT <nil>
PERMISSIONS SEEN 0
```

Cancellation run (same probe, `session/cancel` 50 ms after `session/prompt`):

```
SEND {"jsonrpc":"2.0","id":4,"method":"session/prompt",…}
CANCEL-FIRE                       # notification sent ~50 ms later
SEND {"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"3f2f…4a9a"}}
RECV {"jsonrpc":"2.0","result":{"stopReason":"cancelled"},"id":4}
PROMPT2 RESULT {"stopReason":"end_turn"}
```

`session/cancel` is a **notification** (no id, no response); the in-flight
`session/prompt` request answers with `stopReason: "cancelled"`. A later prompt on the same
session still works.

## 4. Observed behaviour

| Item | Result |
|---|---|
| Protocol version | `1` both ways; JSON-RPC 2.0 over newline JSON |
| `agentInfo` | `{"name":"Antigravity ACP Server","version":"1.5.22"}` |
| `agentCapabilities` | `loadSession:true` (plus non-standard duplicate `load_session`), `promptCapabilities {image:true,audio:false,embeddedContext:true}`, `sessionCapabilities {resume,close,load,list,additionalDirectories}` (duplicated as `session_capabilities`), `auth {logout:{}}`, `_meta.antigravity {tier:true, systemPrompt:{append:true}}` |
| Auth | Four methods advertised: `oauth-personal`, `oauth-business`, `gemini-api-key`, `agent-platform`. No `authenticate` was needed: this install is already signed in (`~/.gemini/antigravity-cli/antigravity-oauth-token`), and `session/new` succeeded. |
| `session/new` result | `sessionId`, `models.availableModels[]` (20 full ids like `gemini-4-neon-high`), `models.currentModelId`, `modes {currentModeId, availableModes[default, accept-edits, plan]}`, `configOptions[]` (`model`, `thought_level`, `mode`), `_meta.antigravity.tier` |
| `session/set_mode` | Exists, `{sessionId, modeId}` → `{}`; also emits `current_mode_update` and `config_option_update` |
| `session/set_model` | Exists in agy (`{sessionId, modelId}` → `{}`) but is **not** in the public ACP schema (which has `session/set_config_option`). A suffixed id (`gemini-4-neon-low`) sets the base model plus `thought_level`. Unknown/invalid values are rejected with `-32602`. |
| `session/set_config_option` | Exists, `{sessionId, configId, value}` → `{configOptions:[…]}`; works for `model`, `thought_level`, `mode` |
| `session/close` | Exists → `{}` |
| `session/update` kinds seen | `available_commands_update`, `usage_update`, `agent_message_chunk`, `session_info_update`, `current_mode_update`, `config_option_update` |
| Stop reasons seen | `end_turn`, `cancelled` |
| `fs/*` calls | **None observed** (client advertised `readTextFile`/`writeTextFile`) |
| `terminal/*` calls | None; `terminal` was advertised as `false` in the probe |
| Permission requests | **None observed** — see §6 |
| Session isolation | One process = many sessions; `--process-per-session` for isolated workers |

Mode switching works before and after prompts; `session/set_mode` before the first prompt
returns `{}` and the `current_mode_update` arrives asynchronously. `agy acp` also emits
`available_commands_update` at the start of *every* turn (17 slash commands/skills).

## 5. Public ACP v1 schema (for unobserved shapes)

Fetched from `https://github.com/agentclientprotocol/agent-client-protocol/releases/latest/download/schema.json`
(HTTP 200, 314 294 bytes, `$defs` with 209 definitions). Relevant facts:

Client → agent requests: `initialize`, `authenticate`, `logout`, `auth/status`,
`session/new`, `session/load`, `session/resume`, `session/list`, `session/delete`,
`session/close`, `session/prompt`, `session/set_mode`, `session/set_config_option`.
Client → agent notifications: `session/cancel`, extension notifications.
Agent → client requests: `session/request_permission`, `fs/read_text_file`,
`fs/write_text_file`, `terminal/create`, `terminal/output`, `terminal/wait_for_exit`,
`terminal/kill`, `terminal/release`, elicitation requests.
Agent → client notifications: `session/update`, auth status, extension notifications.

```go
// RequestPermissionRequest
{
  sessionId: SessionId,
  toolCall:  ToolCallUpdate,   // only toolCallId is required; every other field optional
  options:   PermissionOption[],
  _meta?:    object | null
}
// PermissionOption
{ optionId: string, name: string, kind: PermissionOptionKind }
// PermissionOptionKind = allow_once | allow_always | reject_once | reject_always
// RequestPermissionResponse
{ outcome: { outcome: "selected", optionId: string } | { outcome: "cancelled" } }
```

`ToolCallUpdate` fields (all optional except id): `toolCallId`, `title`, `name`, `kind`,
`status`, `content[]`, `locations[]`, `rawInput`, `rawOutput`.
`ToolKind = read | edit | delete | move | search | execute | think | fetch | switch_mode | other`.
`ToolCallStatus = pending | in_progress | completed | failed`.
`StopReason = end_turn | max_tokens | max_turn_requests | refusal | cancelled`.

`SessionUpdate` discriminant `sessionUpdate`:
`user_message_chunk`, `agent_message_chunk`, `agent_thought_chunk`, `tool_call`,
`tool_call_update`, `plan`, `plan_update`, `plan_removed`, `available_commands_update`,
`current_mode_update`, `config_option_update`, `session_info_update`, `usage_update`,
`notice`, `compaction_update`, `compaction_summary_chunk`, `subagent_update`,
`session_message`, `session_message_chunk`.

`ContentBlock = {type:"text", text} | {type:"image",…} | {type:"audio",…} |
{type:"resource_link",…} | {type:"resource", resource:{…}}`.

`fs/read_text_file` `{sessionId, path, line?, limit?}` → `{content}`;
`fs/write_text_file` `{sessionId, path, content}` → `{}`;
`terminal/create` `{sessionId, command, args[], env[], cwd, outputByteLimit?}` → `{terminalId}`.
Error codes: `-32700/-32600/-32601/-32602/-32603`, `-32800` request cancelled,
`-32000` auth required, `-32002` resource not found.

Client `initialize` capabilities: `{fs:{readTextFile,writeTextFile}, terminal:bool,
session?:ClientSessionCapabilities, subagents?, plan?, auth?, elicitation?}`.
`session/new` accepts `cwd`, `additionalDirectories[]`, `mcpServers[]`, `systemPrompt?`.

## 6. Permission requests: not observed (blocker)

No `session/request_permission` was emitted in any mode, in any run. The cause is that the
account has **no model quota**, so `session/prompt` never reaches a tool call:

```
$ agy -p "Reply with exactly: ok"
error: Individual quota reached. … Resets in 72h34m43s.
AGY_ERROR: {"short_error":"RESOURCE_EXHAUSTED (code 429): Individual quota reached. …","status":"RESOURCE_EXHAUSTED","error_code":429,…}

$ agy --model claude-sonnet-5-5-low -p "Reply with exactly: ok"
error: Third-party quota reached. Please switch to Gemini models or upgrade … Resets in 76h10m42s.

$ agy usage --json
… "groups":[
  {"name":"Gemini Models","buckets":[{"id":"gemini-weekly","remaining_fraction":0,"reset_time":"2026-12-12T22:12:06Z"},…]},
  {"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","remaining_fraction":0,"reset_time":"2026-12-13T01:48:07Z"},…]}]}
```

The ACP server turned that into a plain `agent_message_chunk` containing "Individual quota
reached…" and `stopReason: end_turn`. Retries with the plan's G2 fallback all behaved the
same way:

| Run | Mode applied | Result |
|---|---|---|
| default | none | no tool call, 0 permission requests, `end_turn` |
| `agy acp --mode plan` | flag rejected | process printed usage, `flags provided but not defined: -mode`, initialize timed out |
| plan via `session/set_mode` | `plan` | no tool call, 0 permission requests, `end_turn` |
| accept-edits via `session/set_mode` | `accept-edits` | no tool call, 0 permission requests, `end_turn` |

Confounders ruled out: the probe's cwd was `/tmp/acpdir-*`, which is **not** in
`~/.gemini/antigravity-cli/settings.json` (`{"trustedWorkspaces":["/home/rex"]}`), so
workspace trust auto-approval cannot explain the absence; `--dangerously-skip-permissions`
was never passed.

What is therefore **unverified** for agy specifically: the exact
`session/request_permission` payload it sends, which `optionId`s it offers, whether it
asks for `fs/write_text_file` (it did not use `fs/*` at all), and whether `--mode
accept-edits` asks for shell commands. The schema shape in §5 is the contract; agy's own
binary references `session/request_permission`, `reject_once`-class options
(`PERMISSION_GRANT_LIST_DENY`, `permission.json` presets) and the error string
`session/request_permission RPC failed: %v`, so the flow exists and is reachable once a
turn produces a tool call.

Resolving it needs either quota (wait for the weekly reset or upgrade) or a second probe
that fakes the model endpoint (`--cloud_code_endpoint` / `AGY_LLM_GATEWAY_URL`), which is out
of scope for grounding and would not prove normal behaviour.

## 7. Consequences for endmin-cli

- One `agy acp` process per harness session; `session/new` per stage (the design's
  "one long-lived process per session" holds at the process level, with ACP sessions per
  stage inside it); `--process-per-session` is available for hard isolation.
- Configure per stage with `session/set_mode` and `session/set_config_option`
  (`model`, `thought_level`) — **not** argv. `session/set_model` also works but is
  non-standard; prefer `set_config_option` and fall back to `set_model`.
- `initialize` must advertise `fs.readTextFile`/`fs.writeTextFile` only if the harness
  implements them; `terminal` may stay `false` (agy never asked).
- `session/cancel` must be sent as a notification and the pending `session/prompt` awaited;
  `cancelled` is the expected stop reason.
- Treat `request_permission.toolCall` as a partial `ToolCallUpdate` (id only guaranteed) and
  validate `optionId` against the offered `options`.
- Handle unknown `sessionUpdate` kinds by preserving the raw JSON.
- `end_turn` also covers provider failures (quota/429): a turn can "succeed" with an error
  message chunk, so error detection must look at content, not only the stop reason.

## 8. Buffer ownership

The inbound line read by `acp.Conn` is borrowed, not copied: `params`, `result` and the
`sessionUpdate` `Raw` bytes handed to a `RequestHandler`, a `NotificationHandler`, a
`ClientHandler.SessionUpdate`, or an agent event `SessionUpdateData.Update` are slices of
that line's backing array. They stay valid indefinitely (a line is never reused) but they
are read-only. Any caller that needs to keep or mutate the bytes must copy them first.

`SessionUpdate.UnmarshalJSON` copies because decoders outside the connection (for example a
caller unmarshalling its own JSON) may reuse their input buffers. `acp/borrow.go` probes at
startup whether `encoding/json` still passes subslices of the input to `UnmarshalJSON`; if a
future toolchain stops aliasing, the borrowed fields fall back to copying and the fast path
is disabled rather than reading released memory.

### Mutation detector (`acpcheck` build tag)

`go test -tags acpcheck ./...` turns on an opt-in detector (`internal/borrowcheck/on.go`) that
hashes a borrowed buffer when it is handed to user code and re-hashes it when the call
returns. It covers the synchronous windows the connection controls: notification params,
request params (`serveRequest`), the `sessionUpdate` raw value and its enclosing params, and
the agent runtime's `handleUpdate` fan-out. If a handler writes into the buffer the detector
panics with `acp: <what> mutated borrowed buffer`. Without the tag
(`internal/borrowcheck/off.go`) the guard is a shared no-op function, so normal builds pay
nothing. `scripts/lint.sh` runs the whole test suite with the tag so every in-repo handler is
checked.

The detector only sees mutations that happen before the handler returns. It cannot cover
writes made afterwards, including from another goroutine or after a `json.RawMessage` is
stored for later use, because the borrowed bytes stay valid for the lifetime of the line.
Response results delivered to `Conn.Call` waiters are also unguarded: the bytes cross a
channel and are decoded by the caller after the read loop has processed the line.
