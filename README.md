# endmin

> [!WARNING]
> **This is my personal agent, built for how I work and highly opinionated.** It makes choices for you: how commits look, how code and prose are written, when a reviewer must sign off, what needs approval. These choices are not configurable everywhere and won't be. Use it if they suit you; don't expect it to bend to other workflows.

A coding and ops agent for the terminal. It runs Antigravity's `agy`, any ACP agent, and OpenAI- or Anthropic-compatible APIs, and mixes them: a strong model decides, cheaper ones do the legwork.

![endmin finding a bug, showing the fix and running the tests again](docs/images/terminal.png)

## Install

```sh
curl -fsSL https://raw.githubusercontent.com/sonroyaalmerol/endmin-cli/main/install.sh | sh   # Linux, macOS
irm https://raw.githubusercontent.com/sonroyaalmerol/endmin-cli/main/install.ps1 | iex        # Windows
```

Or `task build` with Go. `ENDMIN_VERSION` and `ENDMIN_INSTALL_DIR` pick a version and folder. The command used to be `endmin-cli`; if you ran `endmin-cli daemon install`, run `endmin daemon install` once more. Git is optional.

## Use

```sh
cd your-project
endmin
```

The first start asks for a model: sign in with Google (recommended, free), OpenRouter or Cloudflare, or paste an API key for any major provider. Then say what you want:

> Orders of 5 loaves already get a discount, it should start at 6. Fix it, with a test.

> nginx on web-1 returns 502 since the last reboot. Find out why.

endmin picks the coding or ops workflow itself. Runs live in a background daemon, so you can close the terminal and come back with `endmin -c`, open `endmin web` instead, or reach it from other machines over [Tailscale](https://tailscale.com).

| Command | What it does |
|---|---|
| `/model`, `/effort` | The model you talk to, and how hard it thinks; from `/model`, the saved models of home, each workflow's orchestrator and every worker, with fallbacks |
| `/changes`, `/undo`, `/redo` | What changed for your last message, and taking it back, with or without Git |
| `/afk` | The model answers questions for you, up to a risk limit |
| `/memory`, `/secrets`, `/instructions` | What is remembered, what is hidden from models, standing instructions |
| `/resume`, `/setup`, `/settings`, `/hotkeys` | Everything else |

## What it insists on

- **Coding** goes through research, design, plan and execute for anything non-trivial. A Reviewer model that is not the orchestrator reviews every pass and the final diff, and the run can't finish with findings open. Work is committed as small one-line commits in your repository's style.
- **Ops** only reads until you approve a plan. Each step has a check and usually a rollback, files are backed up before they change, and GitOps repositories change through commits.
- **Every command** is read in full and judged by its riskiest part. Anything outside the project or on live systems waits for you.
- **Secrets** are replaced with placeholders before any model reads them. Passwords go into a masked prompt.
- **Writing** follows the built-in unslop and technical-writing rules, and code follows a set of engineering principles.
- **Memory** keeps lasting instructions and decisions between sessions, in `~/.endmin-cli`, never in your repository.

## Configuration

Everything lives in `~/.endmin-cli` (or `ENDMIN_DIR`). Use `/settings`, or `endmin config ls` and `endmin config set <key> <value>`. API keys can also come from the environment, such as `OPENAI_API_KEY`.

## More

- [The daemon, its frontends and their protocol](docs/daemon.md)
- [JSON-RPC mode and Go library](docs/rpc.md)
- [How it is built, and how to work on it](docs/development.md)
- [Command isolation, MCP servers and hooks](docs/harness.md)
- [Declarative workflows](docs/extending/workflows.md)
- [External MCP servers](docs/extending/mcp.md)
- [External workflow drivers](docs/extending/drivers.md)
- [OpenTelemetry traces](docs/extending/telemetry.md)
