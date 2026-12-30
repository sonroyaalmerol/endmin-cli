# Declarative workflows

A workflow is a YAML or JSON file, its manifest. The built-in workflows `home`, `coding` and `ops` are written the same way, and yours with stages run on the engine that runs `coding`: each stage has a session of its own, ends with a handoff the next stage starts from, and is recovered when it gets stuck. Home and other workflows start yours like a built-in one, and `/<name> <task>` does too.

## Files and discovery

| Location | Pattern |
|---|---|
| Project | `.endmin/workflows/*.workflow.yaml`, `.workflow.yml`, `.workflow.json` |
| User | `~/.endmin-cli/workflows/*.workflow.yaml`, `.workflow.yml`, `.workflow.json` |

`ENDMIN_DIR` and `--agent-dir` do not change the user path. Project manifests load from the session's directory, not the daemon's. The daemon caches the workflows of a directory until it restarts, so an edited manifest needs a daemon restart. A manifest that fails to load is skipped, and the error goes to the daemon log.

No workflow can take the name `home`, `coding` or `ops`. When two files define one name, the project's wins over the user's, and a manifest wins over an [external driver](drivers.md).

## Validate a manifest

```sh
endmin workflow validate [--agent-dir <path>] <file>...
```

The command checks the manifest, its files and its tools, and looks each `mcp:<server>:<tool>` name up in the [MCP config](mcp.md) without connecting to a server. It prints `valid: <file>` for each manifest that passes, and exits nonzero with every error otherwise.

See [the sample review workflow](examples/review.workflow.yaml) for a complete manifest.

## A workflow with stages

```yaml
document:
  dsl: 2.0.0
  name: release-notes
  summary: Writes the release notes of a version.
prompt: Write for users, not for developers.
stages:
  - name: collect
    contract: ./collect.md
    routes: {advance: write, blocked: recover}
    handoff:
      headings: [Changes]
      with: {blocked: [Evidence]}
    tools: [read_file, git_inspect]
  - name: write
    contract: Write the notes into CHANGELOG.md.
    routes: {done: end, blocked: recover}
    handoff: {headings: [Notes]}
    tools: [read_file, edit_file]
    builds: true
```

| Field | Meaning |
|---|---|
| `document` | `dsl` must be `2.0.0`. `name` is lowercase words joined by `-` or `_`. `summary` tells home's model what the workflow is for, so say when to use it. `title` and `version` are optional. |
| `prompt` | What every session of the workflow is told. |
| `lead` | The model role that leads the sessions, `orchestrator` by default. |
| `stages` | The stages, at most 16. Leave them out for a [workflow without stages](#a-workflow-without-stages). |
| `recovery` | The stage that looks for another approach when one is blocked, the first by default. |
| `outcomes` | What each outcome means, by its name, for the model that chooses one. |
| `limits` | See [limits](#limits). |

`prompt` and `contract` hold text, or the path of a `.md` file next to the manifest or below it. The text reaches the model as written: braces have no meaning.

Each stage has:

| Field | Meaning |
|---|---|
| `name` | The name routes use. |
| `label` | How people see the stage; by default its name. |
| `contract` | What the stage is to do. |
| `starts` | What is the case when a run should start at this stage, such as `facts are missing`: the model that starts it reads it after "when". A run can start at any stage and starts at the first unless told otherwise. |
| `routes` | Where each outcome leads: the name of a stage, `recover` or `end`. |
| `handoff` | `headings` are the `##` headings its handoff must have, and `with` those an outcome needs besides. |
| `artifact` | The file name of the handoff, `<name>.md` by default. |
| `questions` | How many questions the stage may ask the user; without it, none are counted. |
| `tools` | See [tools](#tools). |
| `builds` | The stage does the work itself, so a pause or a restart resumes it instead of starting over. |

The outcomes are `advance`, `fast`, `done` and `blocked`. A stage can end only with those its `routes` have. `advance` and `fast` lead to a later stage, `done` ends the run, and `blocked` starts a recovery pass at the `recovery` stage. When a recovery pass is blocked as well, the run stops and asks the user.

The engine refuses a handoff that lacks a heading and tells the model everything that is wrong with it. The handoff of the last stage is the report that the caller gets.

## A workflow without stages

Leave out `stages` and list `tools` at the top level. The workflow is then one session with your prompt, which ends itself with a report:

```yaml
document:
  dsl: 2.0.0
  name: triage
  summary: Sorts the open issues of the project by urgency.
prompt: ./triage.md
tools: [read_file, grep_search, "mcp:github:list_issues"]
```

## Tools

A session can use only the tools its stage or workflow lists:

- Files: `read_file`, `ls`, `glob_files`, `grep_search`, `edit_file`, `write`.
- Commands: `run_program`, `background`, `run_script`, `project_check`, `git_inspect`, `wait_until`.
- Web: `web_search`, `fetch_content`.
- Code: `code_symbols`, `code_definition`, `code_callers`, `code_callees`, `code_impact`, `code_dependency`, `code_leftovers`.
- MCP servers: `mcp:<server>:<tool>`. The user approves each call. See [MCP servers](mcp.md).

Every session can also ask the user, keep a list of steps, read skills, use memory, look up earlier results and start other workflows. Commands and file changes go through the same approvals, sandbox and `/undo` as those of the built-in workflows.

## Limits

| Field | Meaning |
|---|---|
| `edit_files` | How many files one request of the user may change. |
| `refuse` | Tools that are always refused, with the reason the model is given. |
| `read_only_scripts` | Lets `run_script` only read, and gives the reason. |
