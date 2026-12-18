# Local command sandbox, MCP servers and hooks

Set `ENDMIN_HARNESS` to the absolute path of a JSON file in the daemon's environment before starting the daemon. Keep the file and executables outside repositories and writable only by trusted users. Endmin reads the file when a new run opens. Unset the variable to use the existing defaults. An invalid configuration prevents the run from opening.

To try local command isolation alone, use this file.

```json
{"sandbox":"workspace-write"}
```

## Scope

The default is `off`. Both `read-only` and `workspace-write` restrict local commands run by the workflow command runners, configured stdio servers and hooks. The latter allows project writes, including repository metadata. A command with a working directory outside the project fails. Programs that need sockets, an external cache or a temporary directory may fail. There is no automatic retry without restrictions.

This is command isolation. It does not isolate the daemon, in-process file and Git tools, browser automation, independent ACP agents, or commands already running on a remote host. Commands may still read files and inherited environment variables. Keep credentials out of the daemon environment when running untrusted code. A sandbox does not replace the existing approvals or secret filter.

- Linux amd64 and arm64 use Landlock ABI 3 or later for writes and seccomp to block new network connections. The filter also blocks Unix sockets and io_uring.
- macOS uses the system Seatbelt API to deny network operations and restrict file writes. Apple has deprecated the API. A missing API or refused profile stops the command.
- Windows uses a new native AppContainer identity with no network capabilities for each command. Endmin grants that identity temporary inherited workspace access, revokes it after exit and deletes the profile. Forced termination may leave an orphaned profile or permission entry. Tools must be executable by the container. Use native executables such as PowerShell with explicit arguments. No WSL or container engine is needed.
- Other platforms reject sandboxed commands.

## Configure tools and hooks

The following example uses placeholder paths. On Windows use absolute paths such as `C:\\Tools\\server.exe` in JSON. Endmin passes each argument directly, without shell expansion.

```json
{
  "sandbox": "workspace-write",
  "mcpServers": [
    {
      "name": "docs",
      "command": "/opt/tools/docs-mcp",
      "args": ["--stdio"],
      "env": ["LANG"],
      "tools": ["lookup"]
    }
  ],
  "hooks": {
    "SessionStart": [["/opt/tools/audit"]],
    "PreToolUse": [["/opt/tools/policy"]],
    "PostToolUse": [["/opt/tools/audit"]],
    "SessionEnd": [["/opt/tools/audit"]]
  }
}
```

Only listed tools are exposed to the primary agent. The example adds `mcp__docs__lookup`. Server names and tool names may contain letters, digits, underscores and hyphens. The combined name is limited to 64 characters. Servers receive only named environment variables and OS-required defaults. Missing variables, missing tools or a failed handshake stop setup. Allowlisting a tool authorizes the agent to invoke it. Review the server and its tools first. The existing model output filter applies to tool results.

Hooks run in array order with a ten-second limit per command. They receive one JSON object on standard input with `event`, `cwd`, `tool`, `input` and `failed`. Treat tool input as sensitive and untrusted. No tool output is passed. Session events cover the lifetime of a workflow host. Tool events cover the primary bridge, including configured MCP tools. A nonzero start or pre-tool exit prevents the session or tool call. Post-tool failures are logged and session-end failures are reported during shutdown. A post-tool event marks the return of the call, which may have started a background job.
