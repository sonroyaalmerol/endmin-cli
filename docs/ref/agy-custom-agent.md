# agy custom agents: restricting the tool surface

Probed against `agy` 1.5.22 on 2026-12-10. The account had no model quota, so every
result below comes from capturing the outgoing `streamGenerateContent` request (tool
declarations and system instruction) through a local logging proxy set with
`agy acp --cloud_code_endpoint http://127.0.0.1:<port>`, which forwarded to
`https://daily-cloudcode-pa.googleapis.com`. The request is built before the 429, so the
tool list is exact; model behaviour is not covered.

## Agent file

`agy acp --agent <name>` selects a custom agent. An unknown name logs
`Agent "<name>" not found, falling back to default` (`session_handlers.go:88`) and runs the
default agent silently, so a frontmatter error also looks like a fallback.

Discovered locations (both verified):

- `<workspace>/.agents/agents/<name>.md` or `<workspace>/.agents/agents/<name>/agent.md`
- `<geminiDir>/config/agents/<name>/agent.md`, where `<geminiDir>` defaults to
  `~/.gemini` and is overridden by `agy acp --gemini-dir <abs path>`. A harness-owned
  gemini dir works when `<geminiDir>/antigravity-cli` is a symlink to the real
  `~/.gemini/antigravity-cli` (OAuth token, app data).

Verified frontmatter:

```yaml
---
name: endmin
description: Endmin harness driver.
mainAgent: true
subagent: false
tools: []
skills: []
inheritCustomizations: false
mcpServers:
  - name: workflow
    tools:
      workflow_read: {eager: true}
      workflow_bash: {eager: true}
---
# endmin
<system instructions>
```

The body is injected as `<name>…</name>` in the system instruction.

## Tool surface

| Configuration | Function declarations sent to the model |
|---|---|
| default agent | `read_file run_command manage_task update_steps send_message schedule invoke_subagent define_subagent manage_subagents write_file edit_file search_web run_workflow swarm ask_question` |
| default agent + ACP `mcpServers` | the above + `mcp_<server>_<tool>` per tool + `list_resources read_resource` |
| custom agent, `tools` omitted | `send_message read_file search_web schedule generate_image manage_task` |
| custom agent, `tools: []` | `manage_task` |
| `tools: []` + ACP server, no `mcpServers` entry | `list_resources read_resource manage_task` (MCP tools dropped; `inheritMcp` true or false makes no difference) |
| `tools: []` + `mcpServers: [{name: workflow}]` | `call_mcp_tool list_resources read_resource manage_task`; tools listed as `Lazy` in `<mcp_servers>` |
| `tools: []` + per-tool `eager: true` | `mcp_workflow_workflow_read mcp_workflow_workflow_bash list_resources read_resource manage_task` |

- `tools` entries are native component names checked against a registry. Anything else
  fails the turn with `failed to construct executor: failed to resolve components: unknown
  component: tool "<x>" not found in registry` (tried `mcp`, `call_mcp_tool`,
  `tool_search`, `workflow_read`, `mcp_workflow_workflow_read`, `"mcp(workflow/*)"`, `"workflow/*"`).
- `mcpServers` in agent frontmatter is a list of objects that selects servers by `name`; it
  does not start servers. `command`/`args` there are ignored, and the map and string-list
  forms fail to parse (agent falls back to default).
- Per-server `enabledTools: [..]` filters the listed tools. Per-server `eager: true|[..]|"*"`
  is ignored; eagerness is per tool under `tools: {<tool>: {eager: true}}`. The same shape
  works in `mcp_config.json`.
- Lazy tools are reached through `call_mcp_tool {ServerName, ToolName, Arguments}` and their
  schemas live in `<appDataDir>/mcp/<server>/<tool>.json`, which the model cannot read
  without `read_file`. Use eager tools.
- `skills: []` with `inheritCustomizations: false` removes the `<skills>` block.
- `manage_task` (list/status/send_input/kill background tasks) could not be removed. With no
  `run_command` there are no background tasks to manage.

## System prompt append

`session/new` top-level `systemPrompt` is ignored by agy, for both default and custom
agents. The working form is
`"_meta": {"antigravity": {"systemPrompt": {"append": "<text>"}}}`, matching the
`agentCapabilities._meta.antigravity.systemPrompt.append` advertisement.
`acp.NewSessionParams.SystemPrompt` currently sends the ignored field.

## Not verified

- Whether `mcp_workflow_*` calls produce `session/request_permission` or `tool_call` updates.
- Whether the model, with no quota, actually follows the restricted surface; the
  declarations prove it cannot call a native tool by name.
- `hidden`, `commandExecutionPolicy`, `preloadSkills`, `excludeDefaultComponents` fields.
