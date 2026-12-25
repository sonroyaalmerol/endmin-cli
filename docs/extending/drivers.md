# External workflow drivers

An external workflow driver is a separate process that runs a workflow type over newline-delimited JSON-RPC 2.0 on standard input and standard output. Endmin discovers it from a manifest and exposes it as a workflow type with the entries and tools the manifest names.

## Files and discovery

| Location | Pattern | Opt-in |
|---|---|---|
| Project | `.endmin/drivers/*.driver.yaml`, `.driver.yml`, `.driver.json` | `ENDMIN_ALLOW_PROJECT_DRIVERS=1` |
| User | `~/.endmin-cli/drivers/*.driver.yaml`, `.driver.yml`, `.driver.json` | none |

User drivers always load from `~/.endmin-cli/drivers`. `ENDMIN_DIR` and `--agent-dir` do not change that path. Project drivers load only with `ENDMIN_ALLOW_PROJECT_DRIVERS=1`. The daemon caches the catalog per directory until it restarts, so a manifest edit needs a restart. A manifest that fails to load is skipped and the error goes to the daemon log.

Driver names must be lowercase with no surrounding spaces. The names `home`, `coding` and `ops` are reserved. When sources define one name, the first wins: project files before user files, declarative manifests before external drivers, and built-in workflows always.

## Manifest

```yaml
name: triage
title: Triage alerts
description: Triage an alert and report the cause.
command: /opt/tools/triage-driver
args: ["--stdio"]
env:
  TRIAGE_ENDPOINT: https://alerts.example.com
timeout: 30s
entries:
  - name: triage
    description: Start from an unclassified alert.
tools:
  - name: triage_note
    label: Note
    description: Record a triage note.
    parameters:
      type: object
      properties:
        text:
          type: string
      required: [text]
    executionMode: sequential
```

| Field | Meaning |
|---|---|
| `name` | Required workflow name. Lowercase, no surrounding spaces, not a built-in name. |
| `title`, `description` | Display name and the sentence home lists the workflow with. |
| `command`, `args`, `env` | Required command line. Endmin starts it directly without a shell, with the daemon environment, API keys included, plus `env`, and the session's project directory as working directory. `env` only adds variables. It does not remove inherited ones. |
| `entries` | Start points: `name` and `description`. Names must be non-empty and unique. The first entry is the default. |
| `timeout` | Per-request JSON-RPC timeout. Defaults to `30s`, must be positive and at most `5m`. |
| `tools` | Tools the driver exposes: `name`, `label`, `description`, `promptSnippet`, `promptGuidelines`, `parameters` as a JSON Schema object, `executionMode` (`parallel` or `sequential`), `readOnly` and `defaultActive` booleans. Names must be non-empty and unique. `parameters` must be valid JSON. |
| `input_schema` | Optional JSON Schema for the `args` of a brief. `driver/start` fails without reaching the driver when `args` do not match. Absent `args` are checked as `{}`. |
| `output_schema` | Optional JSON Schema for the `value` of a `done` result. A `value` that does not match turns the outcome into `blocked`, adds the failing path to `report`, and drops the `value`. An absent `value` is checked as `{}`. |

A manifest with a schema that does not compile fails to load.

Unknown fields and extra documents are rejected. YAML manifests are converted to JSON before decoding, so field names follow the JSON tags.

## Protocol

Endmin starts the process when a session of the workflow opens. The two sides speak newline-delimited JSON-RPC 2.0: one JSON object per line on standard input and output. Each endmin request has an integer `id`. The driver answers with `result` or an `error` object with `code` and `message`. Lines over 16 MiB fail the connection. Standard error is captured and appended to the error of a failed call. An unknown method from the driver receives JSON-RPC error `-32601`.

Requests use the manifest `timeout`. On expiration or context cancellation, endmin sends the notification `$/cancelRequest` with `{"id": <request id>}` and fails the call with the context error. `driver/close` uses a two-second timeout.

| Method | Parameters | Result |
|---|---|---|
| `driver/describe` | none | `{tools, commands}`. The manifest `tools` apply when the call fails or returns no tools. |
| `driver/start` | brief | `{finished}` |
| `driver/suspend` | call | `{checkpoint}` |
| `driver/resume` | return | `{finished}` |
| `driver/execute` | `{tool, callId, params}` | `{text, details, isError, terminate}` and optional `finished` |
| `driver/runCommand` | `{name, args}` | optional `finished` |
| `driver/onToolCall` | `{id, toolName, input}` | `{block, details}` |
| `driver/onInput` | `{text, source, hasImages}` | `{action, text, sendAfter}` |
| `driver/onSessionStart` | none | ignored |
| `driver/onAgentSettled` | `{aborted}` | ignored |
| `driver/stop` | none | ignored |
| `driver/close` | none | ignored |

A missing method (`-32601`) is treated as absent for `driver/runCommand`, `driver/onToolCall`, `driver/stop`, `driver/onSessionStart` and `driver/onAgentSettled`. `driver/onInput` returns `continue` on any error.

### Payloads

- brief: `{task, entry, context, from, prior, project, args}`. `prior` is a finished payload. `args` is the JSON value that `input_schema` describes.
- finished: `{workflow, runId, outcome, report, changed, value}`. `value` is the JSON value that `output_schema` describes. `outcome` is `done`, `blocked` or `stopped`. `changed` lists project-relative paths.
- call: `{workflow, why, brief}`.
- return: `{workflow, runId, brief, checkpoint, conversation, call, result, interrupted}`. `call` and `result` are optional.
- `block` on `driver/onToolCall`: `{block, reason}`. A block stops the tool call.
- `driver/onInput` result: `action` is `continue`, `handled` or `transform`, with optional `text` and `sendAfter`.

## Lifecycle

`driver/start` and `driver/resume` may finish the run by returning `finished`. `driver/onToolCall` sees tool calls before they run. Returning a `block` refuses the call. `driver/suspend` runs when the workflow is paused for a call it makes. Its return value is an opaque string that `driver/resume` receives with the call and its result. Closing the driver sends `driver/close`, closes standard input, waits for exit, then kills the process tree if it is still running.
