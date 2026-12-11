# endmin for the agy CLI

This folder is the static part of the `endmin` plugin for the Antigravity CLI
(`agy`). Once installed, the plugin lets Gemini drive the Endmin workflow (Research →
Design → Plan → Execute) through the Go core in `endmin`: `rules/endmin.md` routes
substantial requests into the workflow, the MCP tools start and steer it, and the
hooks deny the tool calls that the active stage forbids.

The plugin only uses the official plugin mechanisms (`plugin.json`, `mcp_config.json`,
`hooks.json`, `rules/`); nothing here reads agy's credentials.

## Install

```bash
endmin-cli install --host agy                # models come from agy itself (agy models)
agy plugin validate <prefix>/adapters/agy  # check the plugin the way agy loads it
```

`install` copies the binary to `<prefix>/bin/endmin-cli`, writes this folder to
`<prefix>/adapters/agy`, generates the three files that embed absolute paths
(`plugin.json`, `mcp_config.json`, `hooks.json`), links the folder into agy as
`<agy config dir>/plugins/endmin` and copies the workflow contracts into the state
directory. `<prefix>` defaults to `$XDG_DATA_HOME/endmin`, else
`~/.local/share/endmin`.

| Flag | Effect |
|---|---|
| `--prefix DIR` | Install location. |
| `--agent-dir DIR` | agy's config directory, where `plugins/` lives. Default `~/.gemini/config`. |
| `--force` | Replace a `plugins/endmin` link that points elsewhere. |
| `--dry-run` | Print the actions without writing. |

Upgrade by running `install` again with the same flags. Remove it with
`endmin-cli uninstall --host agy` (same flags); it keeps `runs/`, `sessions/` and
`workflow-models.json` in the state directory.

## Prerequisites

- The `agy` CLI, installed and signed in: it runs the model, so Gemini through agy is
  the primary model and the Antigravity preferences in `workflow-models.json` apply to it.
  The models themselves are the ones `agy models` lists.
- Worker model providers in `workflow-models.json` with a `baseURL` and a key, for the
  discover and review workers (`discover_worker`) and for `implement_worker` when it
  picks a non-Antigravity model. Keys come from `<PROVIDER>_API_KEY` or
  `<agent dir>/keys/<provider>` (mode 0600). The installer warns when `agy` is
  missing.

## State

| Variable | Purpose |
|---|---|
| `ENDMIN_AGY_DIR` | State directory holding `workflows/endmin` (contracts and `runs/`), `sessions/` and `workflow-models.json`. Default `$XDG_CONFIG_HOME/endmin/agy`, else `~/.config/endmin/agy`. |
| `ENDMIN_AGY_WORKSPACE` | Optional override of the repository a session is bound to; otherwise the workspace root agy reports, else the working directory. |
| `ENDMIN_AGY_MODEL` | Optional primary model id; the first Antigravity preference in `workflow-models.json` otherwise, else the agy CLI's own default. |

The MCP server (`endmin-cli mcp`) and the hooks
(`endmin-cli hook pre-tool-use|session-start|stop`) read `ENDMIN_AGY_DIR`. The
installer writes the value into `mcp_config.json` and `hooks.json`, so agy needs
nothing in its own environment.

## Workspace tools

The bridge also exposes the workspace tools `read_file`, `ls`, `glob_files`, `grep_search`,
`edit_file`, `write` and `bash` as `mcp_endmin_workflow_<tool>`. Use them instead of shell
commands for file work: `read_file` replaces shell file reads, `glob_files` replaces
recursive path listing, `grep_search` replaces shell text search, and `edit_file` replaces
in-place text rewriting. `glob_files` and `grep_search` honour `.gitignore` and
`.git/info/exclude` with case-sensitive matching, always skip `.git`, and read no global
excludes file.

`bash` runs a configurable shell guard. `shellGuard.mode` in `workflow-models.json` is
`off`, `warn` (the default) or `strict`: `warn` prepends one notice per flagged segment and
still runs the command, while `strict` refuses the command without starting it. The guard
follows nested `bash -c`/`sh -c`, `eval`, `xargs` and `timeout`/`nice`/`stdbuf` wrappers up
to a bounded depth; aliases and shell functions are not inspected.

A bare `read_file`, `edit_file`, `glob_files` or `grep_search` call whose arguments match the
bridge schema is checked against the active stage, the workspace paths and the engine gate
before it is allowed.

## Layout

```
<agy config dir>/plugins/endmin -> <prefix>/adapters/agy
├── plugin.json       generated: name, displayName, version, description
├── mcp_config.json   generated: server "workflow" running <prefix>/bin/endmin-cli mcp (timeout 3000 s)
├── hooks.json        generated: PreToolUse (matcher .*), SessionStart and Stop commands
├── rules/endmin.md   routing guidance, always on
└── README.md
```

agy namespaces the tools as `mcp_<plugin>_<server>_<tool>`: `mcp_endmin_workflow_workflow_start`,
`mcp_endmin_workflow_workflow_control`, `mcp_endmin_workflow_workflow_handoff`,
`mcp_endmin_workflow_discover_worker` and `mcp_endmin_workflow_implement_worker`. The hooks accept
both the prefixed and the plain names. In `hooks.json`, `PreToolUse` groups its
commands under a `matcher`; `SessionStart` and `Stop` list the commands directly, as
agy's hooks contract requires (any other shape makes agy skip the whole file). The
contract is documented in the `agy-customizations` docs bundled with the CLI.
