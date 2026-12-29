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

## Coding workers

The setting `workflow.sandbox` is on by default and holds the commands of coding workers to what a build needs. It needs Linux with Landlock ABI 3 or later. On other systems the commands run without it. A mode set through `ENDMIN_HARNESS` is stricter and takes its place.

- Commands may write in the project's checkout, added directories, temporary directories and the caches of common build tools. Endmin also allows the cache paths named in the environment and in Go's own settings.
- Commands cannot read private SSH keys, cloud and cluster logins, password stores, browser profiles or endmin's own settings.
- The network stays available.
- Files that build tools read to fetch private dependencies stay readable. These are `.npmrc`, `.netrc`, `.git-credentials`, the Cargo credentials, and the Docker and GitHub CLI logins.
- A command that the user approves runs without the policy, and so do installs through endmin.
- `sudo` and rootless Podman do not work in it, as the policy blocks programs from gaining privileges.

Inherited environment variables stay visible, so keep credentials out of the daemon's environment. Workers of other workflows, such as operations, are not confined, because their work is to reach servers.

A command that fails after the system refused it access says so in its output. Turn the setting off when a project needs more, for example to deploy over SSH with a key that no agent holds.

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
