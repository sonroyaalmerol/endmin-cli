# endmin

A coding and operations agent for your terminal. It works with Antigravity's `agy`, any ACP agent, and OpenAI-compatible APIs, and lets you mix them: a strong model decides, cheaper ones do the legwork.

![endmin finding a bug, showing the fix and running the tests again](docs/images/terminal.png)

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
go build -trimpath -tags kustomize_disable_go_plugin_support,ts_omit_webclient -ldflags="-s -w" ./cmd/endmin
```

This build strips debug symbols and omits two unused components, kustomize’s Go plugin loader and Tailscale’s admin UI. Use `task debug` for a build with debug symbols.

The installers check the release checksums. Set `ENDMIN_VERSION` to pick a version and `ENDMIN_INSTALL_DIR` to pick a folder.

The command used to be `endmin-cli`. The installers replace it with `endmin` and keep your settings and runs in `~/.endmin-cli`. If you ran `endmin-cli daemon install`, run `endmin daemon install` once more, so the daemon starts with the new command.

You don't need Git installed. endmin uses it when it's there, and otherwise does the same work itself: showing what changed, `/undo`, commits, and cloning and pushing GitOps repositories.

## Getting started

New to AI coding tools? A few words first:

- **A model** is the AI that reads what you write and answers. endmin has none of its own: it uses the models of an account you have, so you connect one before anything else.
- **A provider** is the company whose models you use, such as Google, Anthropic or OpenAI. You either **sign in** with your account, or paste an **API key**, a password the provider gives you for programs like endmin, and pay for what the models do.
- **A run** is endmin working on something you asked for. It goes on in the background, so you can close the terminal and come back to it.

**1. Start it in your project folder.**

```sh
cd your-project
endmin
```

**2. Connect a model.** The first time, endmin opens a short setup. Only the first step is needed: how endmin reaches an AI model. Not sure what to pick? Take the one marked *recommended*: you sign in with a Google account, with no key and no card. Each choice says what it is and what it costs while the cursor is on it. If you write to endmin before you have connected one, the setup opens by itself, and your message goes out as soon as a model is there.

Everything else in the setup is optional and can wait: GitHub, your name on commits, your other devices, web search, and starting with the machine. `/setup` brings it back any time, and what you skip is asked for when something needs it: a `git push` that has to sign in asks you there and then, and goes on. `/model` changes the model you talk to, `/effort` how hard it thinks.

Models can come from:

- **A sign-in:** your Google account (Antigravity's models, through the `agy` program, which endmin installs when you sign in without it), OpenRouter (the sign-in makes an API key you can revoke there), or Cloudflare (Workers AI).
- **An API key** for Anthropic, OpenAI, Google Gemini, xAI, Mistral, DeepSeek, Groq, Cerebras, Together AI, Fireworks AI, Hugging Face, NVIDIA, Baseten, OpenRouter, Vercel AI Gateway, OpenCode Zen and Go, Ollama Cloud, Moonshot, MiniMax, Xiaomi MiMo, Ant Ling, and the coding subscriptions of Z.ai, Zhipu, Kimi, Qwen and Xiaomi.
- **Any other** OpenAI- or Anthropic-compatible API, or an ACP agent, with `endmin config`.

What endmin knows about each model, such as its name, how much it can read at once and what it costs, comes from [models.dev](https://models.dev). A copy is built in, and the daemon fetches a fresh one once a day.

**3. Say what you want.**

> Orders of 5 loaves already get a discount, it should start at 6. Find out why and fix it, with a test.

> nginx on web-1 returns 502 since the last reboot. Find out why.

endmin works out whether that is coding or ops. `/switch-workflow`, or a message that only says "ops workflow", changes it by hand, and the new workflow is told about the project and what the old one did: the run, its plan and report, the systems worked on and the plans applied. You also don't have to switch for a single task of the other kind: while coding, "reset the test data in the staging database" goes to an ops worker, and while deploying, "add a health check to the Dockerfile" goes to a coding worker, each with what the session knows.

`/changes` shows what a model changed for your last message, `/undo` takes it back and `/redo` brings it back again. It works in any folder, with or without Git (`/git-init` turns a plain folder into a repository with everything recorded so far as commits, each with its real time), and also offers to take back commits the model made. Files you edited since are left alone. The snapshots are in endmin's own folder, so nothing is added to your Git history or stash.

Leaving your desk? `/afk` has the model answer the questions you would have been asked, at once, even in the middle of something. It stays within a risk limit: `low`, `medium`, `high` (the default) or `extreme`, set with the `afk.risk` setting or for one absence with `/afk medium`. Anything riskier is declined and left for you, and passwords and other secrets are never asked of a model. `/afk` again when you are back shows what was decided, and the model is told it can ask you again. Passwords, tokens and keys are never asked for in the chat either: when a model does, it is told to use the secret prompt instead.

**4. Use cheaper models for the legwork, if you like.** `/scoped-models` lists the jobs below. Pick one and add one or more models to it. They are tried in order, so the second takes over when the first runs out of quota.

| Job | What it does | When empty |
|---|---|---|
| Primary | Talks to you, plans and decides | the model you picked |
| Scout | Reads the code and finds what matters | Primary |
| Implementer | Writes the code | Primary |
| Reviewer | Reviews changes | Primary |
| Technician | Works on servers, networks and clusters | Implementer, then Primary |
| Linux, Windows, Network, Kubernetes technician | The same, for one platform | Technician |
| Classifier | Picks the workflow and watches that work stays on topic, with as little thinking as the model allows | Reviewer, then Primary |
| Compactor | Summarizes when a conversation gets too long | Primary |
| Vision | Describes images to models that cannot see | images need a model that can see |

A good start is a strong Primary, and one cheap, fast model for Scout, Implementer and Classifier.

Each model in a job can run at its own effort, from `none` to `max`. You choose it when you add the model, and **set effort** changes it later. The same model can be in a job twice, such as at `high` and then at `low` as the fallback. In `workflow-models.json` the effort follows the model after a colon, as in `zai/glm-5.4:high`. A model without that level runs at the nearest lower level it has. In the Primary job, a level you set with `/effort` during a run takes precedence over the model's level, and a model without an effort follows `/effort`.

Other commands worth knowing:

| Command | What it does |
|---|---|
| `/instructions` | Give standing instructions to every model, or to some |
| `/memory` | See what is remembered between sessions, and remove it |
| `/secrets` | See what is hidden from the models, and change it |
| `/resume` | Attach to a run going on, or open an earlier session |
| `/setup` | Set up models, GitHub, other devices and more |
| `/settings` | Change settings, by section: models, sign-in, workflow, remote access, storage and more |
| `/hotkeys` | Show every command and shortcut |

`endmin --help` lists the flags.

**5. Close the terminal whenever you like.** Your runs live in a background daemon that `endmin` starts by itself, and go on without the terminal, also when the daemon restarts. `endmin -c` goes on with the run of your folder, and `endmin web` opens the browser instead, which can do everything the terminal can. Each terminal and each tab is a place of its own; open the same run in two and both follow it.

**6. Use it from anywhere.** Take the step "Your other devices" of `/setup` to put the daemon on your [Tailscale](https://tailscale.com) network. Then the web UI is at its name there, and `endmin --remote <name>` is the terminal on another machine. Ask to see what is being built and endmin gives you a link that works from where you are: nobody forwards a port. Only your own Tailscale user gets in. See [the daemon](docs/daemon.md).

## Coding

Small requests are answered directly. Larger ones go through research, design, plan and execute, each in a fresh session, and the result is reviewed and tested before you get it. You can type at any point to steer.

A Reviewer model reads every implementation, fix and refinement pass as soon as it ends. The primary model sends its findings back to the implementer and runs the checks, but never reviews a pass itself, and the run cannot finish as done while findings are open. Pass review never falls back to the primary model, so set a Reviewer model that differs from it.

Before a task counts as done, a Reviewer model that did not write the change checks the whole diff against your task and the plan. When it finds something left, the work goes back with its findings, at most three times; what is still open then is written in the report. Turn it off with the `workflow.verify` setting.

In design, you are asked about the choices that shape the result and that nothing in the project settles: one question at a time, with a recommended answer first. It asks at most eight, never what it can find out by reading, and never the same thing twice in a task. Your answers go into the design, and those that hold beyond the task into memory. With `/afk`, the model takes its own recommendation.

When a task is done, endmin commits what it changed in small commits you can read one at a time, each with a one-line message in the style of your repository's history and no model's name in it. Files you had changed before the task are left out. Turn it off with the `workflow.commit` setting.

Drop files on the terminal or paste them with ctrl+v. Images are shown to the model. Other files and very long pastes are attached by reference, so they don't fill the context, and temporary copies are deleted when the session ends.

For web frontends, the agent is told which components your project already has, builds a component library before pages when there is none, and has to look at its work in a real browser.

Put project rules in `AGENTS.md` or `CLAUDE.md`, and skills in `.agents/skills` or `.claude/skills`. You are asked once whether a repository may instruct the models.

Docs, commit messages and pull requests that endmin writes follow the unslop and technical writing rules. Before a run is committed, and before a pull request is opened, a Reviewer model rewrites the sentences that break a rule. endmin keeps a rewrite only when every code span, link and number in it stays the same. `/unslop` and `/technical-writing` run the same rules on any text you give them. Code follows a set of engineering principles, such as `/principle-fix-root-causes` and `/principle-test-behavior-not-implementation`. The reviewer that verifies a finished run checks every place where a fixed rule finds a sign of a broken principle. The `workflow.unslop` setting turns the rewrite off.

Skills published on GitHub install with `/skills add obra/superpowers` (or any repository or folder URL, such as `https://github.com/cursor/plugins/tree/main/pstack`), or `endmin skills add <url>`. endmin finds every skill in it, lets you tick the ones to use, a folder at a time if you like, and follows the branch from then on. The URLs live in the `skills.sources` setting, so your skills move with your settings.

## Ops

Ask about a server, a network device or a Kubernetes cluster and endmin works on it over ssh or with kubectl. It supports Linux, Windows, common firewalls, plain Kubernetes, Helm, Argo CD and Flux.

- It only reads until you approve a change. You see the whole plan, each step has a check, and most have a rollback.
- GitOps repositories are changed through a commit. You see the diff first, then choose whether to sync right away.
- It looks up current image tags and chart versions, with release notes, before it suggests an upgrade.
- It reads the manual on the target before it uses a flag.
- Signed in to Cloudflare, it works on your account too: DNS, tunnels, Workers, rules and the rest of its API. Every call it makes is checked against Cloudflare's own description of the API before you see it, and changes go through the same approved plans, with a check for each step. A new token or secret that Cloudflare returns is kept from the model.
- Before each step of a plan runs, it backs up the files that step changes, also root's, and offers to put them back if the plan fails. Backups go to `~/.endmin-cli/backups` unless the `backup.repository` setting names another folder or `sftp:host:/folder`. They stay small on their own: every backup of the last week stays, then one a day for a month, and the first backup of each set of files, the state before any change, stays until the size limit (2 GiB by default) needs its room. Settings `backup.keep_all`, `backup.keep_daily` and `backup.max_mb` change that. The format is restic's, without a password, so `restic --insecure-no-password` can read them in an emergency; restic itself is not needed.
- Every command a model runs is read in full, including what runs inside `bash -c`, `$(...)` or a pipe into `sh`, and judged by its riskiest part. Changes outside the project, to live systems, or that cannot be read beforehand wait for your approval. Besides yes and no, you can answer "find a safer way": the command doesn't run, and the model goes on to look for a less risky way to the same goal instead of stopping.

## Names

Ask to rename a concept and it changes everywhere at once: types, functions, variables, comments and docs, in every spelling (`JobStream`, `job_stream`, `JOB_STREAM`). In Go, endmin follows the types and checks that the result compiles before it writes a single file. Changes in other languages are shown to you first. Strings, JSON fields and SQL are listed for you to look at and never changed. Terms can also be merged, split or retired, and are kept in `glossary.toml` in your project, so later sessions use the right ones. `/undo` takes a rename back.

## RFCs

Both workflows can read any RFC from the RFC Editor's own copies instead of quoting one from memory. The tool does the reading: it takes out the page breaks, finds the sections from the table of contents, and returns just the section asked for with the errata reported against it. It lists the MUST and SHOULD sentences of a section, gives an ABNF rule with every rule it uses, finds the paragraphs that mention something, and says when an RFC was replaced and by which. The index and errata are downloaded once a day and each RFC once, to `~/.endmin-cli/rfc`.

## Memory

What you say that should last is kept for later sessions: how you want things done, what you changed or rejected in something it made, decisions, and facts about your systems. You don't have to ask for it, and you are told each time. Plain tasks and questions leave nothing behind.

Each memory is a sentence or two, filed under this project or every project, and under code, design, ways of working, systems or decisions. Saying something again adds nothing, and changing your mind replaces what was there. `/memory` shows it all and removes what you don't want, and "Remember lasting instructions" in `/settings` (`memory.learn`) turns it off. It is kept in `~/.endmin-cli`, never in your repository. A decision model such as Clef as the classifier makes it noticeably more accurate, but any model will do.

## Secrets

Passwords, tokens and keys are replaced with placeholders before a model reads anything. A string that only looks like a secret because of its name, such as `password: …`, goes to the classifier model first. It sees the lines around the string with the string masked, never the string itself, and lets through what is plainly no secret: references, placeholders, settings, hashes. Whatever it calls a secret, or isn't sure about, you're asked about. Keys in a known format are always hidden and asked about. Decision models such as Clef, on Ollama Cloud (`ollama-cloud/clef`) or Cloudflare (`cloudflare/@cf/cloudflare/clef-2`), suit the classifier role best: they also pick the workflow, check that a stage stays in scope and judge stage outputs. When a password is needed, you type it into a masked prompt and the model never sees it. When a new one is needed, such as for a database user ops is about to create, endmin makes it to the system's rules and shows it to you once; the model only gets a placeholder that commands fill in.

One limit: a random string with nothing nearby to say what it is may not be recognized.

## Configuration

Everything lives in `~/.endmin-cli`, or wherever `ENDMIN_DIR` points. Use `/settings` in the terminal, or:

```sh
endmin config ls
endmin config set default.effort high
```

API keys can also come from the environment, for example `OPENAI_API_KEY` or `OPENROUTER_API_KEY`. OpenAI, Z.ai, Ollama Cloud, OpenCode, DeepSeek and OpenRouter work out of the box. Other OpenAI-compatible endpoints and ACP agents can be added under `providers` in `workflow-models.json`.

## More

- [The daemon, its frontends and their protocol](docs/daemon.md)
- [JSON-RPC mode and Go library](docs/rpc.md)
- [How it is built, and how to work on it](docs/development.md)

See [local command isolation, MCP servers and hooks](docs/harness.md) for optional harness settings.
