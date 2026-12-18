# The daemon

endmin runs as one daemon per agent directory. The daemon does everything: it owns the runs, and it decides what each frontend shows and what happens when you do something there. The terminal UI and the web UI only draw.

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
| `endmin-cli setup` | Goes through the setup in plain text, such as where there is no real terminal. |
| `endmin-cli web` | Opens the web UI in the browser, starting the daemon when none runs. |

Only one daemon runs per agent directory (`<agent-dir>/daemon.lock`). It listens on `<agent-dir>/daemon.sock`, which only the user can open, and serves the web UI on `web.addr`.

## Screens

Each frontend, be it a terminal or a browser tab, has a screen of its own in the daemon: its own dialogs, composer, folder and conversation. What you do in one never moves another. What they share are the runs: open the same run in two places and both follow it, each in its own way.

A screen waits 15 minutes for a frontend whose link dropped, or a tab that was reloaded, and is as it was. After that, or after the daemon restarted, a new screen goes on with the same run.

## Runs outlive their frontends

Closing the terminal or the browser tab leaves a run going. `/resume` lists the runs going on first, marked running, waiting for you or idle, and then the saved ones; `endmin-cli -c` goes on with the newest of the folder. `/new` ends the run on the screen.

Runs are saved in `<agent-dir>/runs` as they go. A daemon that starts again, after a crash, an update or a reboot, takes up those that were going on. A run that did nothing for 2 hours (`daemon.idle_close`) with nobody looking is closed, which ends its agent processes, and stays saved. Restoring a run does not count as doing something.

A terminal of another release than the daemon replaces it with its own, which takes the runs up.

## Getting started

`internal/ui/setup` takes the user through what is missing, one question at a time, and `internal/ui/setup/steps` has the steps. A step finds out by itself whether it is done, also when it is done elsewhere. When something cannot go on without one, such as `git push` without a sign-in, every screen asks, whoever answers first answers for all, and it goes on.

GitHub is signed in to with a token whose page comes filled in, or by a code in the browser with an OAuth app in `github.client_id`. Where GitHub's own program `gh` is there and signed in, its sign-in is used; it is never needed. Agents reach GitHub through the `github` tool, and git through a credential helper that is set for the daemon's own processes only. Passwords go to programs of this machine, never over the network.

## From other machines

With `tailscale.enabled`, which the step "Your other devices" sets, the daemon is a machine of its own on your tailnet, without Tailscale being installed:

- `endmin-cli --remote <name>` opens the terminal on it, and the web UI is at `http://<name>`, or `https` where your tailnet has certificates.
- Only the Tailscale user who owns the daemon gets in, and those in `tailscale.allow`. Tagged machines never do.
- A sign-in that sends the browser back to `localhost` works from a remote terminal too: the terminal catches it and passes it on.
- The `preview` tool serves what is being built, a dev server or a folder, the way each viewer reaches the machine: on this machine directly, over the LAN or an SSH session's address, or on the tailnet. A public link, by Tailscale Funnel, is only made with your yes.

On `web.addr` the web UI answers this machine only. `web.remote_config_writes` lets in every machine that reaches the address; as nothing says who they are, they can do anything here.

## A screen is made of components

Like a web page, a screen is a document: the daemon sends what is on it, and each thing that can be done there names the action to send back. `internal/ui/view` is the vocabulary:

- **Slots** are the places of a screen: `top`, `log`, `aside`, `doing`, `write`, `foot`, `dialog` and `page`.
- **Nodes** are what is in them: text, Markdown, code, a diff, a block that folds, a table, a chart, a list to pick from, a field, the composer. A node says what something is and means (`tone: warning`), never how it looks.
- **Actions** have a name, `do`, that means nothing to a frontend: it sends it back with the option or the text, as a form does. They may name a key and a label, for a key, a button or both.
- **Patches** change a screen: `put` a slot, `add` a node, `swap`, `grow`, `head` or `drop` one, set the `keys`, or ask for an `effect` outside the screen, such as to open a page, copy, or save a file.

So a feature made of these reaches every frontend at once, with no change to any. One that needs a new kind of node works before a frontend knows it, which shows the words in it. Lint keeps the frontends from importing anything that knows more.

What a frontend does by itself is what would feel slow over a distance: typing, moving and filtering in a list, scrolling, folding, spinners and clocks, and completing commands, which come with the composer. Everything else is one event, and what comes of it is the next patch.

## Writing a frontend

Frontends speak CBOR to the daemon over any stream: the unix socket `<agent-dir>/daemon.sock`, or port 7879 on the tailnet, compressed. `internal/ui/daemon/wire` defines it, and it is small:

1. `hello` with the version.
2. `screen.open` with a name for the screen and, coming back, the number of the last patch it has.
3. The daemon pushes `screen` frames: patches, and the number of the last.
4. `screen.event` sends what the user did, numbered.

Nothing is asked and waited for, so a slow link delays what comes but holds nothing up, and the daemon joins what gathers while a link is busy. After a link dropped, the frontend opens the screen again and gets what it missed, and sends the events it has no answer for again; the daemon takes none twice.

`internal/ui/daemon/client` does all of that in Go: a frontend takes `Patches`, applies them to a `view.Screen`, draws it, and calls `Do`. `cmd/endmin-cli/setup.go` is a whole one in some two hundred lines of plain text. The web UI (`internal/ui/web`) is the same with HTML over server-sent events, where the browser's own way to reconnect does the rest.
