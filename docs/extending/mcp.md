# External MCP servers

Declarative workflow steps can list tools from external Model Context Protocol servers. Which servers exist comes from `mcp.json`, `mcp.yaml` or `mcp.yml`. For MCP servers configured through `ENDMIN_HARNESS`, see [the command sandbox reference](../harness.md). That host bridge has its own naming and approval rules.

## Config files

| Location | Lookup order | Opt-in |
|---|---|---|
| User directory `<agent-dir>` | `mcp.json`, `mcp.yaml`, `mcp.yml` | none |
| Project `<project>/.endmin` | `mcp.json`, `mcp.yaml`, `mcp.yml` | `ENDMIN_ALLOW_PROJECT_MCP=1` |

`<agent-dir>` defaults to `~/.endmin-cli` and changes with `ENDMIN_DIR` or `--agent-dir`. The first existing file in each directory is used. Unknown fields and extra JSON or YAML documents are rejected. A project server name that matches a user server name is an error. Without `ENDMIN_ALLOW_PROJECT_MCP=1`, project files are ignored.

The config has one top-level key, `mcpServers`, mapping a server name to its settings:

```yaml
mcpServers:
  github:
    command: /opt/tools/github-mcp
    args: ["--stdio"]
    env:
      GITHUB_TOKEN: token-value
    timeout: 30s
    allow_tools: [list_issues, get_issue]
    trust_read_only: false
    bypass_approval: false
  docs:
    url: https://mcp.example.com/mcp
    headers:
      Authorization: "Bearer token"
```

| Field | Meaning |
|---|---|
| `command`, `args`, `env` | Start a stdio server. The process inherits the daemon environment, API keys included. `env` only adds variables. It does not remove inherited ones. |
| `url`, `headers` | Connect to a Streamable HTTP server with the given headers. |
| `timeout` | Timeout for initialization, tool listing and tool calls. Defaults to `30s` and must be positive. |
| `allow_tools` | List of tool names the server exposes. Empty allows every tool the server lists. Names cannot contain whitespace, wildcards or colons. |
| `trust_read_only` | Defaults to false. When false, endmin clears read-only annotations reported by the server. |
| `bypass_approval` | Defaults to false. Server-side opt-in required before a manifest can skip approval for this server's tools. |

A server must set exactly one of `command` or `url`. Server and tool names must be non-empty and cannot contain whitespace, control characters, `*`, `?` or `:`. Surrounding whitespace around `command` or `url` is rejected. Endmin treats servers as untrusted by default: every tool call needs approval unless both the manifest and the server opt out. The declarative driver opens its manager on first external tool use and closes it when the driver closes. Read-only annotations are only trusted with `trust_read_only: true`.

## Manifest usage

A step lists an external tool as `mcp:<server>:<tool>`. The manifest `mcp` section controls the policy:

- `allow_tools`: when non-empty, only listed `mcp:<server>:<tool>` names may appear in any step.
- `allow_read_only`: every external tool in a `read_only: true` step must be listed here.
- `bypass_approval`: an external tool listed here skips step approval only when its server also sets `bypass_approval: true`.

Any external tool not covered by both bypass lists requires approval for the step. The server must exist in the effective config and, when its `allow_tools` is non-empty, list the tool.

`endmin workflow validate [--agent-dir <path>] <file>...` checks these names against the config without connecting to servers. The runtime manager checks the same server and `allow_tools` rules. See [Declarative workflows](workflows.md).

## Bridged tool names

Step tools reach the model through provider-safe names: `mcp__<server>__<tool>`. Characters outside letters, digits, `_` and `-` become `_`. Names longer than 64 characters are shortened and end with `_` followed by a short hash. A name already used in the step also gets that suffix. The manifest name stays `mcp:<server>:<tool>`, and policy and approval refer to the manifest name.

Tool results return to the model through the model output filter. Server standard error captured during a failed call is appended to the error.
