# snry-mwp for the agy CLI

This folder is the static part of the `snry-mwp` plugin for the Antigravity CLI
(`agy`). Once installed, the plugin lets Gemini drive the MWP workflow (Research →
Design → Plan → Execute) through the Go core in `snry-mwp`: `rules/mwp.md` routes
substantial requests into the workflow, the MCP tools start and steer it, and the
hooks deny the tool calls that the active stage forbids.

The plugin only uses the official plugin mechanisms (`plugin.json`, `mcp_config.json`,
`hooks.json`, `rules/`); nothing here reads agy's credentials.

## Install

```bash
snry-mwp install --host agy                # models come from agy itself (agy models)
agy plugin validate <prefix>/adapters/agy  # check the plugin the way agy loads it
```

`install` copies the binary to `<prefix>/bin/snry-mwp`, writes this folder to
`<prefix>/adapters/agy`, generates the three files that embed absolute paths
(`plugin.json`, `mcp_config.json`, `hooks.json`), links the folder into agy as
`<agy config dir>/plugins/snry-mwp` and copies the workflow contracts into the state
directory. `<prefix>` defaults to `$XDG_DATA_HOME/snry-mwp`, else
`~/.local/share/snry-mwp`.

| Flag | Effect |
|---|---|
| `--prefix DIR` | Install location. |
| `--agent-dir DIR` | agy's config directory, where `plugins/` lives. Default `~/.gemini/config`. |
| `--force` | Replace a `plugins/snry-mwp` link that points elsewhere. |
| `--dry-run` | Print the actions without writing. |

Upgrade by running `install` again with the same flags. Remove it with
`snry-mwp uninstall --host agy` (same flags); it keeps `runs/`, `sessions/` and
`mwp-models.json` in the state directory.

## Prerequisites

- The `agy` CLI, installed and signed in: it runs the model, so Gemini through agy is
  the primary model and the Antigravity preferences in `mwp-models.json` apply to it.
  The models themselves are the ones `agy models` lists.
- `pi` with Pi auth for the discover worker (`agy_worker` in Research) and for
  `implement_worker` when it picks a non-Antigravity model. The scout runs the
  extension at `<pi agent dir>/extensions/agy-worker/scout.ts`, where the pi agent
  dir is `$PI_CODING_AGENT_DIR`, else `~/.pi/agent`. The installer warns when `agy`,
  `pi` or that extension is missing.

## State

| Variable | Purpose |
|---|---|
| `SNRY_MWP_AGY_DIR` | State directory holding `workflows/mwp` (contracts and `runs/`), `sessions/` and `mwp-models.json`. Default `$XDG_CONFIG_HOME/snry-mwp/agy`, else `~/.config/snry-mwp/agy`. |
| `SNRY_MWP_AGY_WORKSPACE` | Optional override of the repository a session is bound to; otherwise the workspace root agy reports, else the working directory. |
| `SNRY_MWP_AGY_MODEL` | Optional primary model id; the first Antigravity preference in `mwp-models.json` otherwise, else the agy CLI's own default. |

The MCP server (`snry-mwp mcp`) and the hooks
(`snry-mwp hook pre-tool-use|session-start|stop`) read `SNRY_MWP_AGY_DIR`. The
installer writes the value into `mcp_config.json` and `hooks.json`, so agy needs
nothing in its own environment.

## Layout

```
<agy config dir>/plugins/snry-mwp -> <prefix>/adapters/agy
├── plugin.json       generated: name, displayName, version, description
├── mcp_config.json   generated: server "mwp" running <prefix>/bin/snry-mwp mcp (timeout 3000 s)
├── hooks.json        generated: PreToolUse (matcher .*), SessionStart and Stop commands
├── rules/mwp.md      routing guidance, always on
└── README.md
```

agy namespaces the tools as `mcp_<plugin>_<server>_<tool>`: `mcp_snry-mwp_mwp_mwp_start`,
`mcp_snry-mwp_mwp_mwp_control`, `mcp_snry-mwp_mwp_mwp_handoff`,
`mcp_snry-mwp_mwp_agy_worker` and `mcp_snry-mwp_mwp_implement_worker`. The hooks accept
both the prefixed and the plain names. In `hooks.json`, `PreToolUse` groups its
commands under a `matcher`; `SessionStart` and `Stop` list the commands directly, as
agy's hooks contract requires (any other shape makes agy skip the whole file). The
contract is documented in the `agy-customizations` docs bundled with the CLI.
