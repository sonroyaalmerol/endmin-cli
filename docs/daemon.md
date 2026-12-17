# The daemon

endmin runs as one daemon per agent directory. The daemon owns the runs; the terminal UI and the web UI are frontends attached to it, and every frontend sees the same runs as they happen.

```
endmin-cli (terminal) ─┐
endmin-cli (terminal) ─┼─ unix socket ── endmin-cli daemon ── runs, models, settings
browser ───────────────┴─ HTTP (web.addr) ─┘
```

## Commands

| Command | What it does |
|---|---|
| `endmin-cli` | Opens the terminal UI on the daemon, and starts the daemon in the background when none runs (it logs to `<agent-dir>/daemon.log`). |
| `endmin-cli daemon` | Runs the daemon in the foreground. Flags that change the daemon go here: `--acp-command`, `--acp-arg`, `--agy`, `--addr`, `--fs`, `--log-level`, `--permission-timeout`, `--cancel-grace`, `--no-web`. |
| `endmin-cli daemon install` | Starts the daemon at login: a systemd user service on Linux, a launchd agent on macOS, a logon task on Windows. `uninstall` removes it. |
| `endmin-cli daemon status` | Says whether a daemon runs, where its web UI is and how many runs it has. |
| `endmin-cli daemon stop` | Stops the daemon and every run with it. A service manager starts it again. |
| `endmin-cli web` | Opens the web UI in the browser, starting the daemon when none runs. |

Only one daemon runs per agent directory (`<agent-dir>/daemon.lock`). It listens on `<agent-dir>/daemon.sock`, which only the user can open, and serves the web UI on `web.addr`.

## Runs outlive their frontends

Closing the terminal or the browser tab leaves a run going. `/resume` lists the runs going on first, marked running, waiting for you or idle, and then the saved sessions; picking a run attaches to it. `endmin-cli -c` attaches to the newest run going on in the folder before it resumes a saved one. The web UI lists every run, whichever frontend started it. `/new` and closing a run from the web UI end it for every frontend.

A frontend that attaches late gets the run's events from its start: the daemon keeps every event of each run, with streamed text joined, and numbers them, so a frontend knows which it has.

## The protocol

Frontends speak CBOR to the daemon over any stream: the unix socket now, a network link later. The protocol is made for a link where each round trip is slow, so it never puts one between the user and the screen.

- **Nothing is read on demand.** A frontend subscribes to topics (`runs`, `config`, `sessions`, the `workspace` of a folder) and gets a snapshot; from then on the daemon pushes the whole new value when it changes. The run a frontend attached to pushes its events and its state. The frontend answers every question from what it holds: a terminal redrawing every second asks the link nothing.
- **Writes show at once.** A settings change is checked with the same code the daemon uses, shown at once, and sent on; if the daemon refuses it, the change is taken back and a notice says why. Answers to permission and UI requests go without waiting, and the daemon applies a frontend's requests about one run in the order they were made.
- **Starting a run attaches to it** in the same round trip. Requests never wait for each other, and one a frontend stops waiting for is cancelled in the daemon.
- **A slow link carries less.** Events waiting for a link that fell behind go in one frame, and text streamed meanwhile is joined. Topic values a link has no room for are skipped for the newest.
- **A dropped link costs only what was missed.** The client links again by itself, subscribes again, and attaches to each run from the last event it has; text it got half of comes without that half.
- **Frames are compact.** CBOR with integer keys for the frame itself, deterministic encoding so the daemon tells a changed value by its bytes, and event payloads decoded by the frontend straight into its own types.

`internal/daemon/wire` defines the protocol, `internal/daemon` serves it and `internal/daemon/client` is a frontend's side of it, with the adapters the terminal UI runs on.
