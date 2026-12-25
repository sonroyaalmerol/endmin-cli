# History

`endmin history` and the `history` tool read what past sessions and workflow runs kept under `<agent-dir>` without changing it. Use them to check what earlier work did instead of guessing.

## CLI

Every command accepts `--agent-dir <path>`. Without it the CLI uses `ENDMIN_DIR` or `~/.endmin-cli`.

| Command | Output |
|---|---|
| `endmin history sessions [--all] [--cwd <path>]` | Stored sessions, newest first, as id, updated time, live state, project directory and title. The default is the current directory's sessions; `--all` lists every project and `--cwd` picks another directory. |
| `endmin history events [--type <name>]... [--grep <regexp>] [--offset <n>] [--limit <n>] [--bytes <n>] [--count <field>] [--sum <field>]... <session-id>` | One session's events, each as a sequence number, RFC 3339 time, type and compact JSON data. Long data is clipped to `--bytes` bytes, 200 by default. `--count` groups matching events by `type` or by a dotted JSON field path and prints each group's count. `--sum` adds up the numeric fields it names inside each group. |
| `endmin history runs` | Workflow run ids kept in the workflow store. |
| `endmin history read <path>` | A run directory listing or a file inside a run. The path must stay under `runs/`, such as `runs/run-abc123/state.json`. |

Pass `--type` to keep only the listed event types. Repeat the flag to keep more than one type. A `--grep` filter keeps events whose type or data matches the regular expression. Use `--offset` to skip matching events and `--limit` to cap the page. A page with more events prints the next offset. The default page holds one hundred events. With `--count`, no paging applies and the output has one row for each group, most frequent first.

## Tool

Every workflow receives the `history` tool. Its actions are `sessions`, `events`, `runs` and `read`, with the same filters as the CLI. `sum` adds up numeric fields in a `count` grouping. The tool takes the project directory from the session, so `sessions` needs `all: true` to list other projects. Known secrets are redacted from event data before it is clipped or grouped.
