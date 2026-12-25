# Declarative workflows

A declarative workflow is a workflow type defined by a YAML or JSON manifest. Each step runs a stage worker, branches, retries or waits. Home and other workflows start it like a built-in type, using the entries named by the manifest's top-level steps.

## Files and discovery

| Location | Pattern | Opt-in |
|---|---|---|
| Project | `.endmin/workflows/*.workflow.yaml`, `.workflow.yml`, `.workflow.json` | none |
| User | `~/.endmin-cli/workflows/*.workflow.yaml`, `.workflow.yml`, `.workflow.json` | none |

User manifests always load from `~/.endmin-cli/workflows`. `ENDMIN_DIR` and `--agent-dir` do not change that path. Project manifests load from the session's directory, not the daemon's working directory. A daemon started inside one project does not show that project's manifests to sessions elsewhere. The daemon caches the discovered catalog per directory until it restarts, so a manifest edit needs a daemon restart. A manifest that fails to load is skipped and the error goes to the daemon log.

The names `home`, `coding` and `ops` are reserved. When two files define one workflow name, the first source wins: project files before user files, declarative manifests before external drivers, and built-in workflows always.

## Validate a manifest

```sh
endmin workflow validate [--agent-dir <path>] <file>...
```

Validation loads the manifest, checks its structure, tools, prompts, limits and expressions, and checks every `mcp:<server>:<tool>` name against the MCP config. It reads config files and connects to no server. `--agent-dir` sets the directory for `mcp.*`. Without `ENDMIN_ALLOW_PROJECT_MCP=1`, project `.endmin/mcp.*` files are ignored. Set it to validate tools from project config. The command prints `valid: <file>` for each manifest that passes and exits nonzero with every error otherwise. For each manifest that passes, it also lists the steps that need approval based on the manifest alone. These are steps with `approval: true`, a mutating tool, or an external MCP tool that the manifest does not list in `mcp.bypass_approval`. Approval expressions and server-side bypass settings depend on runtime values and are not listed.

The JSON Schema for manifests is `internal/workflow/declarative/spec/workflow.schema.json`. A complete example is [the sample review manifest](examples/review.workflow.yaml).

## Top-level fields

| Field | Type | Meaning |
|---|---|---|
| `document` | object | Required. `dsl` must be `1.0.0`. `name` is the workflow name in lowercase. Optional `namespace`, `version`, `title` and `summary`. |
| `input` | map of strings | Initial workflow variables, available to expressions and shown to step workers with the other variables. |
| `input_schema` | JSON Schema | Schema for the arguments of a call. See [Arguments and results](#arguments-and-results). |
| `output_schema` | JSON Schema | Schema for the value that a finished run returns. |
| `mcp` | object | External MCP policy: `allow_tools`, `allow_read_only` and `bypass_approval` lists of `mcp:<server>:<tool>` names. See [MCP servers](mcp.md). |
| `timeout` | duration | Overall run timeout, positive and at most 24h. |
| `limits` | object | `max_steps` and `max_retries` default to 0 and accept any non-negative value. `max_steps` 0 stops when a step repeats with the same output and outcome. `max_retries` 0 retries a `try` while the failure is new. `timeout` is the default step timeout, defaults to 5m and accepts up to 24h. |
| `do` | list of steps | Required, at least one step. |

Durations are Go duration strings such as `30s`, `5m` or `1h30m`.

## Arguments and results

A manifest that has a schema which does not compile fails to load.

The arguments of a call must be a JSON object that matches `input_schema`. Each argument sets the variable of the same name and replaces the value from `input`. A string argument keeps its text. Any other argument becomes compact JSON.

When a run ends with `done`, Endmin builds the result value from the variables named in the `properties` of `output_schema`. For a property whose `type` does not allow `string`, Endmin reads the variable as JSON. A property without a `type` stays a string. If the value does not match the schema, the run ends `blocked`, returns no value and adds the validation error to the report.

```yaml
input_schema:
  type: object
  required: [target]
  properties:
    target: {type: string}
output_schema:
  type: object
  required: [failures]
  properties:
    failures: {type: integer}
```

## Steps

Each entry in `do`, and in the `do` list of a `try` or `catch`, is a mapping with one key. That key is the step name, which must be unique across the manifest, and the value is the step body. A step body has exactly one of `call`, `switch`, `try` or `wait`, and optional `timeout` and `then`.

`then` names another step in the same list or `end`, which finishes the run, including from a `try` or `catch` list. Without `then`, the next step in the list runs.

### call

```yaml
- review:
    call: endmin:stage
    with:
      role: reviewer
      prompt: Review the current change.
      tools: [read_file, grep_search]
      read_only: true
      approval: true
      output_artifact: review.md
      export:
        as: findings
```

`call` must be `endmin:stage`. `with` fields:

| Field | Meaning |
|---|---|
| `role` | Model role for the step worker. Defaults to `orchestrator`. |
| `prompt` | Instructions for the step worker. A path resolves relative to the manifest directory and must stay inside it. |
| `tools` | Tools offered to the step worker: names from the built-in tool list or `mcp:<server>:<tool>` names. |
| `tool_rules` | List of `tool` and `when` pairs. A listed tool is active only when every rule for it is true. |
| `read_only` | Forbids mutating tools and requires external MCP tools to be listed in `mcp.allow_read_only`. |
| `approval` | `true`, `false` or a boolean expression. Any step with a mutating tool or an external MCP tool that has not opted out needs approval regardless. |
| `output_artifact` | Relative path under the run's artifacts directory. The step report is written there and appended to later prompts. |
| `export.as` | Variable name that receives the step report, or its outcome when the report is empty. |

Built-in tool names are `ls`, `read_file`, `glob_files`, `grep_search`, `git_inspect`, `wait_until`, `write`, `edit_file`, `run_program`, `project_check`, `break_check`, `run_script` and `background`. Mutating tools are `write`, `edit_file`, `run_program`, `project_check`, `break_check`, `run_script` and `background`.

### switch

`switch` holds an ordered list of branches with `when` and `then`. The first true `when` jumps to its target. If none matches, the step's own `then` applies, or execution continues with the next step in the list. A target is a step in the same list or `end`.

### try

`try` holds `do` steps and optional `catch` entries. When a step in `do` fails, the `do` list is retried from its first step up to `limits.max_retries` times. When `max_retries` is 0, it is retried while each failure is new. If it still fails, the step outcome becomes `blocked` and the first matching `catch` runs. A `catch` entry matches when its `on` value is empty, `error`, `failure` or `blocked`. Without a matching `catch`, the run ends blocked. A rejected approval, a step limit error and a repeated step are not retried or caught.

### wait

`wait` has `seconds`, `duration`, `url` and `tcp`, with at least one set. `seconds` or `duration` delays first. `url` probes an HTTP URL until it answers, and `tcp` probes a TCP address until it accepts connections. Polling uses the step timeout. A successful wait sets the outcome to `done`. `seconds` and `duration` must not exceed 24h.

## Expressions

`switch` branches, `approval` expressions and `tool_rules` conditions take boolean CEL expressions over the string variables. Those variables are `outcome`, the input variables, the properties that `input_schema` lists in `required`, and the variables set by `export.as` and `output_artifact`. A dotted variable name is addressed through `vars["name"]`. The simple forms `name == "value"`, `name != "value"` and `name in ["a", "b"]` are accepted with bare values as well. Expressions that name an undeclared variable, produce a non-boolean value or exceed the evaluation cost limit fail validation or evaluation.

`outcome` is the normalized outcome of the last completed step: usually `done` or `blocked`.

## Approvals and tool policy

A step requires approval before running when any of these holds:

- The manifest sets `approval: true`, or the expression evaluates to true.
- The step lists a mutating built-in tool. These tools have no bypass.
- The step lists an external MCP tool not covered by both the manifest's `mcp.bypass_approval` list and the server's `bypass_approval: true` setting.

The approval prompt names the step, the workflow and any mutating tools. Rejection stops the run with outcome `stopped` and the step does not run. If the prompt is dismissed without an answer, the run stops with outcome `stopped` and the step does not run. If no approver is available, such as a non-interactive run, the run stops with outcome `stopped`. The error says the step needs approval and no approver is available.

A step worker runs its own tool loop in the project directory. Shell commands assessed as high risk are refused inside a step because a step has no shell approver, and the configured shell guard still applies. A step worker's file changes are recorded for `/undo` like other worker changes. When the run ends, the driver closes any MCP servers it opened.

## Resume

A declarative run checkpoints its position, variables, artifacts and retry counts when it pauses for a called workflow. The checkpoint resumes in the same step list. When a call returns, its report is available as the `result` variable and the returned outcome is the current `outcome`.
