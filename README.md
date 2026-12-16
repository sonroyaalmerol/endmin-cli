# endmin-cli

A coding and operations agent for your terminal. It works with Antigravity's `agy`, any ACP agent, and OpenAI-compatible APIs, and lets you mix them: a strong model decides, cheaper ones do the legwork.

There is also a web UI (`endmin-web`), a JSON-RPC mode and a Go library.

## Install

Linux and macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/sonroyaalmerol/endmin-cli/main/install.sh | sh
```

Windows, in PowerShell:

```powershell
irm https://raw.githubusercontent.com/sonroyaalmerol/endmin-cli/main/install.ps1 | iex
```

Or build it yourself with Go:

```sh
go build ./cmd/endmin-cli
go build ./cmd/endmin-web
```

The installers check the release checksums. Set `ENDMIN_VERSION` to pick a version and `ENDMIN_INSTALL_DIR` to pick a folder.

## Start

```sh
cd your-project
endmin-cli
```

Then say what you want. The first time, use `/login` to sign in or store an API key, and `/scoped-models` to choose which models do what.

| Command | What it does |
|---|---|
| `/model`, `/effort` | Change the model or how hard it thinks |
| `/scoped-models` | Choose models for research, coding, review and ops |
| `/switch-workflow` | Move between coding and ops |
| `/instructions` | Give standing instructions to every model, or to some |
| `/secrets` | See what is hidden from the models, and change it |
| `/update-agy` | Install or update the agy CLI |
| `/resume` | Open an earlier session |
| `/hotkeys` | Show every command and shortcut |

`endmin-cli --help` lists the flags.

## Coding

Small requests are answered directly. Larger ones go through research, design, plan and execute, each in a fresh session, and the result is reviewed and tested before you get it. You can type at any point to steer.

Drop files on the terminal or paste them with ctrl+v. Images are shown to the model. Other files and very long pastes are attached by reference, so they don't fill the context, and temporary copies are deleted when the session ends.

For web frontends, the agent is told which components your project already has, builds a component library before pages when there is none, and has to look at its work in a real browser.

Put project rules in `AGENTS.md` or `CLAUDE.md`, and skills in `.agents/skills` or `.claude/skills`. You are asked once whether a repository may instruct the models.

## Ops

Ask about a server, a network device or a Kubernetes cluster and endmin works on it over ssh or with kubectl. It supports Linux, Windows, common firewalls, plain Kubernetes, Helm, Argo CD and Flux.

- It only reads until you approve a change. You see the whole plan, each step has a check, and most have a rollback.
- GitOps repositories are changed through a commit. You see the diff first, then choose whether to sync right away.
- It looks up current image tags and chart versions, with release notes, before it suggests an upgrade.
- It reads the manual on the target before it uses a flag.

## Secrets

Passwords, tokens and keys are replaced with placeholders before a model reads anything. If a string only looks like a secret, endmin asks you. When a password is needed, you type it into a masked prompt and the model never sees it.

One limit: a random string with nothing nearby to say what it is may not be recognized.

## Configuration

Everything lives in `~/.endmin-cli`, or wherever `ENDMIN_DIR` points. Use `/settings` in the terminal, or:

```sh
endmin-cli config ls
endmin-cli config set default.effort high
```

API keys can also come from the environment, for example `OPENAI_API_KEY` or `OPENROUTER_API_KEY`. OpenAI, Z.ai, Ollama Cloud, OpenCode, DeepSeek and OpenRouter work out of the box. Other OpenAI-compatible endpoints and ACP agents can be added under `providers` in `workflow-models.json`.

## More

- [JSON-RPC mode and Go library](docs/rpc.md)
- [Web server for several users](docs/multi-user.md)
- [How it is built, and how to work on it](docs/development.md)
