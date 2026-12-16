# endmin-cli

## Overview

endmin-cli is a headless Go harness and workflow engine for Antigravity's `agy`, generic ACP agents and OpenAI-compatible APIs. It runs a governed Research → Design → Plan → Execute pipeline and exposes it through an interactive TUI, a JSON-RPC stdio server, a multi-user Web UI and an embeddable Go library. The engine owns prompt text, stage transitions and permissions; frontends can steer, answer permissions and abort, but never inject a prompt.

## Install

Linux / macOS:

```sh
curl -fsSL https://raw.githubusercontent.com/sonroyaalmerol/endmin-cli/main/install.sh | sh
```

Windows (PowerShell):

```powershell
irm https://raw.githubusercontent.com/sonroyaalmerol/endmin-cli/main/install.ps1 | iex
```

Both installers verify the release SHA-256 checksum and install `endmin-cli` and `endmin-web` (into `~/.local/bin` on Linux/macOS and `%LOCALAPPDATA%\endmin\bin` on Windows). Override with `ENDMIN_VERSION` (e.g. `v0.1.0`) or `ENDMIN_INSTALL_DIR`; set `ENDMIN_NO_MODIFY_PATH=1` on Windows to skip updating the user `PATH`.

## Build & CLI Usage

```sh
go build ./cmd/endmin-cli
go build ./cmd/endmin-web
```

`endmin-cli` runs the TUI when stdin and stdout are both terminals and speaks JSON-RPC over stdio otherwise. `--rpc` and `--tui` force either mode and are mutually exclusive; `-c`/`-r` require the TUI.

| Flag | Meaning |
|---|---|
| `--rpc`, `--tui` | Force JSON-RPC stdio or the terminal UI |
| `-c`, `--continue`, `-r`, `--resume` | Resume the last session, or pick one (TUI only) |
| `--cwd <path>` | Working directory for the TUI |
| `--model <provider>/<id>` | Default model; a bare id means `antigravity/<id>` |
| `--effort <name>` | Default effort level |
| `--add-dir <path>` | Additional readable directory, repeatable |
| `--acp-command <cmd>`, `--acp-arg <arg>` | Register an ephemeral `acp` provider |
| `--agent-dir <path>` | Agent state directory |
| `--agy <path>` | Path to the agy binary |
| `--fs` | Advertise ACP filesystem capabilities |
| `--log-level <level>` | `debug`, `info`, `warn` or `error` |
| `--permission-timeout <dur>`, `--cancel-grace <dur>` | Permission wait and cancel grace |

Subcommands:

- `mcp-bridge --socket <path>` — the bridge helper the workflow host advertises to the agent; the token comes from `ENDMIN_BRIDGE_TOKEN`.
- `workflow ls|cat <vpath>` and `workflow export [--all] <run-id> <dir>` — inspect and export the virtual workflow store.
- `config ls|get|set|unset|secret|models|import` — read and write the settings database (`config secret set` takes the value on stdin and never echoes it).
- `memory show|set-instructions [--for workflow:<type>|role:<role>]|set-rule|consolidate|clear` — read and curate the persistent user and repo memory in `<agent-dir>/memory.db`, which never lives inside a project repository.
- `version` — print the build version.

Every flag overrides its setting for one process only; the settings database stays the source of truth.

## Architecture

- `acp` — ACP transport, types, client handlers and process hosting.
- `agent` — per-session runtimes and backends (`acp`, `agy`, in-process `api`): prompt lifecycle, event bus, permission policy chain, file access confinement.
- `core` — public embeddable API and workflow host: runs, events, steering, follow-ups, permissions, stage policy, the JSON-RPC stdio server.
- `internal/workflow` — workflows:
  - `adapter` — the contract between the host and a workflow type: `Type`, `Deps` and the `Driver` the host talks to.
  - `types/coding` — Research → Design → Plan → Execute over a Git repository. Its engine owns the tools, commands, stage transitions, the output judge, the discovery, implementation and refine workers, the worker briefs and the routing prompt.
  - `types/ops` — operating live systems, this machine or hosts over ssh. It has no stages and only puts the reusable pieces below together.
  - `stages/*` — reusable stages (`research`, `design`, `plan`, `execute`), each with its name, handoff file and contract.
  - `tools/toolkit` — turns a list of tools into a `Driver`, blocks agent tool kinds such as `bash` under any alias, and compacts command output; also the `secret_request` tool.
  - `tools/opstools` — read-only tools over `command/remote`: `ops_targets`, `ops_manual`, `ops_exec`, `kubectl_read`, `http_check`, `net_check`, `version_check`, `ops_wait`.
  - `tools/changeplan` — `change_plan`, the one path for changes: approval, step-by-step apply with checks, rollback, risk gate and audit log.
  - `tools/browser` — `browser`, a headless Chromium driven with Playwright (playwright-go) for the coding workflow's primary model and implementer: pages read as accessibility snapshots with refs to act on, actions answered with only what changed, console messages and screenshots; the driver and Chromium are downloaded once after the user agrees.
  - `tools/gitops` — changes to systems whose desired state is in Git: checkouts the harness owns, the coding file tools over them, manifest evaluation, and a push only after the user has seen the diff.
  - `worker` — everything about worker models, for any workflow: model pools with inheritance and failover, teams of specialists, the one function that runs a worker's loop (in process or through agy), the live view of every worker in the UI, and its log under `<agentDir>/workflow-logs`, which `/workflow-workers` opens.
  - the package itself is the runtime of staged runs: run store, virtual file system, checks and code graph.
- `internal/command` — running programs:
  - `execrun` — processes on this machine.
  - `remote` — shell commands on a target, local or over ssh: profiles each target's OS, login shell, dialect (POSIX sh or PowerShell), sudo mode and installed tools; binds secrets on standard input; settles host keys, ssh passwords and sudo passwords with the user.
  - `readonly` — the strict read-only check for sh and PowerShell command lines, and the list of programs a command runs.
- `internal/modelio` — the one gate everything a model reads passes, and the `Middleware` interface to add to it.
- `internal/secrets` — the middleware that keeps secrets out of what models read, and the session's vault; `scan` finds strings that look like secrets.
- `internal/guidance` — the user's guidance for every model: standing instructions by audience, the repository's AGENTS.md once trusted, Agent Skills discovery, `read_skill` and `/skill` prompts.
- `internal/manifests` — Kubernetes manifest evaluation in process: strict YAML, kustomize and Helm builds, typed checks of built-in kinds, how Argo CD and Flux build a repository, and a server-side dry run.
- `internal/memory` — persistent user and repo memory: curated instructions and rules, an auto-learned topic index, the run journal and its consolidator, and the compaction-surviving renderer.
- `internal/spec` — stage graph, schemas, model config and ports. Standard library only.
- `internal/llm` — in-process OpenAI-compatible and Anthropic clients, worker tools, failover and the MCP server.
- `internal/settings` — settings store, provider catalog and the agy install lifecycle.
- `internal/base` — shared OS utilities: atomic files, locks, process trees, the embedded append-only store, scratch dirs, path and network guards.
- `internal/tui`, `internal/webui` — the terminal and web frontends.
- `cmd/endmin-cli`, `cmd/endmin-web` — the two binaries.

`internal/spec` is a stdlib-only leaf. `acp` depends only on `internal/base`; `agent` never imports a workflow type, and only `core` imports the workflow types, through the one registry line in `core/core.go`. `internal/command`, `internal/secrets` and `internal/modelio` know nothing of workflows, and `workflow/tools` nothing of the types that use it. `internal/lint` fails the tests when a package points the wrong way or lacks a description.

**Adding a workflow type.** A new type, such as a sysadmin or R&D workflow, is a package under `internal/workflow/types` whose `Type()` returns an `adapter.Type`: a name, a routing prompt, a contract tree built with `workflow.ContractFS` from the stages it reuses and its own worker briefs, and a `New` that builds its `adapter.Driver`. Add it to `builtinTypes` in `core/core.go`, and it is selectable with the `default.workflow` setting, a task's `workflowType`, or `/switch-workflow <type>` in a session (with no type it lists them). Give it a one-sentence `Description`: the classifier model reads it to decide where a request belongs. A session's first message moves to a clearly better type by itself, with a notice saying why and how to go back; a later message asks first, because a switch starts a fresh agent session without the conversation so far, and a type the user turned down is not offered again. Neither happens when the caller chose the type or the session is not interactive. The footer always names the current type. `/switch-workflow` works before the first message and during a run, where it offers to stop the run and carry the request over. Every switch restarts the agent process, because agents such as agy read the tool list once per process. The run store and run state still assume the four standard stages, in that order; a type with a different sequence needs those generalised first.

## Providers & Configuration

A model names its provider, and the provider `kind` picks the transport. Every model key is `<provider>/<id>`, so `antigravity/gemini-3-pro` and `acp/my-agent/fast` fail over identically.

- `antigravity` — the built-in default. Runs `agy acp` with the harness-owned `endmin` custom agent in an isolated `--gemini-dir`.
- `acp` — any ACP agent command, declared under `providers` with `command`, `args` and `env`, or registered for one process with `--acp-command`/`--acp-arg`. Models read `acp/<id>`; `acp/default` lets the agent choose.
- `api` — the default kind when nothing is declared. An in-process ACP agent (`agent`) over any OpenAI-compatible endpoint, without the agy CLI.

Without `--model`, a run starts `antigravity` when allowed, otherwise the first allowed provider.

Settings live in `<agent-dir>/settings.db` (`internal/settings`), where `<agent-dir>` is `--agent-dir`, then `ENDMIN_DIR`, then `~/.endmin-cli`. Keys are edited with `endmin-cli config` or the Web UI `/config`; secrets are write-only.

Model routing lives in `<agent-dir>/workflow-models.json`. `roles` holds one `provider/model` chain per pool — `primary`, `scout`, `reviewer`, `implementer`, `technician`, `technician-linux`, `technician-windows`, `technician-network`, `technician-kubernetes`, `compactor`, `classifier`, `vision` — and every chain is a failover order that may use glob patterns such as `provider/*`. The top-level feature blocks are `providers`, `evidence`, `shellGuard` and `fastBreaker`; `maxTokens`, `contextWindows`, `presets`, `excludeProviders` and `skills` also live there. A legacy `driver` or `stages` key is decoded and ignored. The `providers` map adds or overrides a provider with `baseURL`, `apiKeyEnv`, `jsonSchema` and `tools`.

Built-in base URLs: `openai` → `https://api.openai.com/v1`, `zai` → `https://api.z.ai/api/paas/v4`, `ollama-cloud` → `https://ollama.com/v1`, `opencode-go` → `https://opencode.ai/inference/go/v1`, `deepseek` → `https://api.deepseek.com/v1`, `openrouter` → `https://openrouter.ai/api/v1`.

An API key resolves in this order: the provider's `apiKeyEnv`, then `<PROVIDER>_API_KEY` (upper-cased, non-alphanumerics replaced with `_`), then `<agentDir>/keys/<provider>`, which must be a regular file with mode 0600.

## Ops Workflow

A first message that is clearly ops work, `/switch-workflow ops`, or `default.workflow = ops` starts an ops session. The model works on targets: `local`, or an ssh destination such as an alias from `~/.ssh/config` or `user@host`.

- **Targets tell the model what it is writing for.** The first time a target is used, the harness probes the shell ssh starts (bash, zsh, fish, cmd, PowerShell…) and then reports the OS, release, user, sudo mode and installed admin tools. Commands then run in POSIX sh on every Unix-like host, whatever the login shell, and in Windows PowerShell on every Windows host, whether the login shell is cmd or PowerShell.
- **Manuals before flags.** `ops_manual` reads `man`, `--help`, `git help`, `Get-Help` or `/?` on the target itself, optionally only the lines about one flag. `change_plan` refuses a step that runs a program whose manual was not read on its target in the session, and `ops_exec` points at the manual when a program rejects a flag.
- **Reads are vetted, changes are approved.** `ops_exec` runs only what the read-only check accepts, in the target's dialect: no writes, redirections to files, command substitution, background jobs, never-ending followers or reads of secret values. Every change goes through `change_plan`: each step has a run command, a check that exits 0 only when it worked, and a rollback where one exists. The user sees the whole plan, then approves each step before it runs, or the rest of the plan at once (a one-step plan asks once); the harness runs each step and its check, stops at the first failure, and offers the rollbacks newest first. Every command and result is appended to `<agentDir>/ops-logs/<date>.jsonl`. The agent's own `bash`, `write` and `edit` tools are refused.
- **A technician for each platform.** The primary model names the targets of a task, and the harness, which has probed them, picks the worker: `technician-linux` (Linux and other Unix), `technician-windows` or `technician-network` (OPNsense, pfSense, OpenWrt, VyOS, EdgeOS, Cumulus, SONiC). Clusters are named by kubectl context and go to `technician-kubernetes`, which is told the version and what the harness found installed to manage the cluster: Argo CD, Flux, other controllers, Helm releases or none. It looks up what owns an object before changing it, and with GitOps it changes or reports the Git source, not the live copy. Each has its own instructions (`internal/workflow/types/ops/platforms`) and its own pool in `/scoped-models`. A task across platforms goes to `technician`, with the notes of every platform in it. An empty specialist pool inherits `technician`, which inherits `implementer`. Devices that offer only a vendor command line, such as Cisco IOS, are not supported: commands need a POSIX shell or PowerShell.
- **The worker does the work.** When the `technician` pool, or the `implementer` pool it inherits, has an API or agy model, the primary model gets only `ops_worker`, `ops_targets`, `ops_manual`, `change_plan` and `secret_request`, and hands tasks to the worker, which has every read tool and its own `change_plan`. The worker's plans still need the user's approval, and it cannot propose extremely risky ones (deleting data, disks or volumes, rebooting, cutting network or login access, destroying cloud or cluster resources): those come back to the primary model with the worker's evidence. Without a worker model the primary model gets the read tools itself.
- **Secrets never reach the model.** `secret_request` asks the user in a masked dialog; the model writes `{{secret:NAME}}`, the value is bound as a shell variable on the script's standard input, never in arguments, and every tool result has it replaced by the placeholder again. Values live in memory for the session only; `ENDMIN_SECRET_<NAME>` supplies one without a UI. When an ssh host refuses keys and the agent, the user is asked for the password and `endmin-cli` serves it to ssh as its askpass program; when sudo needs a password, it is checked before the command runs and fed to `sudo -S`. A password is kept for the session once accepted; a refused one is forgotten and asked for again, three times at most. Connections to a host are shared for five minutes under `<agentDir>/ssh`.
- **Upgrades are looked up, not remembered.** `version_check` reads the registry or chart repository of container images and Helm charts: the newest tag of the same variant, the newest within the same major and minor version, its digest, the default values a chart changes, and the release notes in between when the source publishes them on GitHub or Codeberg, with what may break first. Public sources only, without credentials.
- **Waiting is a tool.** `ops_wait` watches a Kubernetes object until it is ready, gone, or, for an Argo CD Application or Flux Kustomization, at a given commit; or repeats a read-only check until it passes; or just pauses. It returns the moment the wait is over, and early when the object cannot get there. Sleeping in a command is refused.
- **After a push, you decide when it syncs.** `gitops_publish` finds the Applications and Kustomizations that use the changed files and asks whether to sync them now. Argo CD is asked to refresh, or to sync where automatic sync is off, never with pruning; Flux is asked to reconcile. `gitops_sync` offers the same later.
- **GitOps changes go through Git.** When a cluster's desired state is in a repository, the technician checks it out with `gitops_checkout` into `<agent-dir>/ops-checkouts` (a local clone is never touched: its origin is cloned), finds and edits files with `gitops_read`, `gitops_grep`, `gitops_edit` and the other file tools of the coding workflow, and runs `gitops_evaluate`. With a kubeconfig context it reads the cluster's Argo CD Applications and Flux Kustomizations to build the path the way they do — plain manifests, kustomize, or a Helm chart from the repository or from a Helm or OCI repository with the `$values` files — into their namespace; without, the files decide. It reports YAML errors, duplicate objects, unknown or mistyped fields of built-in kinds, and a server-side dry run of every object with what it would create or change by field path, PodSecurity and other warnings, and no values. Everything runs in process with kustomize, Helm and client-go, so no CLI is needed. `gitops_publish` commits and pushes only after the user has seen the diff and agreed.
- **Host keys are the user's call.** When ssh does not know a host, or the host's key has changed, the harness asks before anything is sent: it shows the fingerprint the host presents next to the saved one, offers refusing first when the key changed, and on approval saves exactly that key in the user's `known_hosts` (`ssh-keygen` keeps the previous file as `known_hosts.old`). Without someone to ask, the host is refused.

## Secrets and the Models

Everything a model reads passes one gate (`internal/modelio`), installed where text leaves the harness: the model API client, agent sessions (system prompt, prompts, steering, file reads), the tool bridge (results, errors, progress) and the prompts of worker processes. `core.WithModelInput` adds middleware of your own; the first one is always the secret filter, which works by fixed rules and never asks a model:

- **Known secrets are replaced** by a placeholder, `{{secret:NAME}}`: what you typed into a secret prompt, the harness's own provider keys, and what you confirmed. Base64, URL and JSON forms of a value are covered, and the single lines of a private key.
- **Strings that look like secrets are put to you.** The rules know the key formats of some 440 services (from [betterleaks](https://github.com/betterleaks/betterleaks), MIT; its scripts that send a key to its provider are left out), private keys, password hashes, passwords in URLs, headers and command lines, and values assigned to names such as `password`. The question shows where the string is and a masked preview. Until you answer, or when nobody can, the string is hidden.
- **"It is not a secret" is remembered** for later sessions as a keyed hash in `<agentDir>/not-secrets.json`. Secrets are never written to disk.
- **`/secrets`** lists what was flagged and changes any answer, hides a string the rules missed, and forgets the remembered answers.
- **Files stay intact.** When a model edits a file it saw with placeholders, the real values are put back, but only in a file that already holds them. A value found in output cannot be used in commands until you allow it.

Workers on agy models are covered the same way. Each runs in an `agy acp` process of its own with every native tool off, and gets the tools an API worker gets, behind the gate. When agy does not load that restricted definition, or a worker calls a tool of agy's own, the worker is stopped (`core/agentworker.go`). The harness does not control the tools of other ACP agents: for a worker on one of those, only the prompt passes the gate.

One limit: a random string with nothing around it to say what it is, such as a bare hash, is not flagged.

## Workflow Pipeline & Governance

`internal/spec` holds the kernel: a stage is an input string and one schema-validated output. Verdicts are a closed set — `accept`, `revise`, `recover`, `halt`. `revise` repeats a stage and is capped at 2 revisions, `recover` restarts research, and `halt` ends the run.

| Stage | Output file | Required headings | Outcomes |
|---|---|---|---|
| `research` | `01_research/output/research.md` | Findings, Evidence, Open questions | advance, fast, done, blocked |
| `design` | `02_design/output/design.md` | Approach, Alternatives, Risks, Acceptance criteria | advance, blocked |
| `plan` | `03_plan/output/plan.md` | Steps, Verification, Risks | advance, blocked |
| `execute` | `04_execute/output/execution.md` | Changes, Checks, Deviations, Remaining risks | done, blocked |
| `discover` | `01_research/output/findings.md` | Findings, Paths | advance, blocked |
| `implement` | `04_execute/output/report.md` | Changes, Checks | done, blocked |
| `review` | `04_execute/output/review.md` | Verdict, Findings | approve, changes, blocked |
| `brief` | `00_brief/output/brief.md` | none | advance |
| `operate` | ops worker report | Findings, Changes, Next | done, blocked |

Every output is capped at 16 KiB, must be valid UTF-8, and must not be a tool transcript in place of prose. A `fast` research handoff skips Design and Plan and runs Execute under a circuit breaker on context pressure, tool turns and spend.

- **Virtual workflow store.** Run files and stage contracts are keys in an embedded store, not files on disk: `workflow.Open(<agentDir>, contracts)` opens `<agentDir>/workflow-store.db` and serves it as a standard-library `vfs.FS` rooted at `<agentDir>/workflows/workflow`. The contracts come read-only from the workflow type: its stage packages and worker briefs. `workflow-locks` and `workflow-logs` stay on disk.
- **Governance.** Prompts originate only in the engine. The permission chain is `StagePolicy` → extension policies → `WithPolicy` → frontend `RespondPermission`; a frontend that does not answer in time is treated as a reject and cancellation always wins. `StagePolicy` rejects tools inactive in the stage, rejects writes, deletes, moves and command execution outside Execute, and rejects paths outside the working directory plus additional directories. Inbound `steer` text is queued in FIFO order and delivered between tool rounds when the active agent supports mid-turn steering, otherwise when the turn settles; `follow_up` is delivered after all pending work; the `queue.steeringMode` and `queue.followUpMode` settings choose one-at-a-time or all-at-once delivery; `abort` sends ACP `session/cancel`, returns queued user messages to the frontend, resolves pending permissions as cancelled and kills the process once the cancel grace expires.
- **Verification and memory.** `workflow_check` runs only detected project checks — `go.mod`, `package.json` scripts, `Cargo.toml` and `Makefile`/`Taskfile.yml` targets — or the array in `<cwd>/.endmin/checks.json`; it never accepts free-form commands. Outside Execute it runs in a detached worktree at HEAD, and in Execute it executes in the working tree and diffs against a cached baseline (`new`, `pre-existing`, `fixed`, `flaky`).
- **Persistent memory.** Path-scoped rules, an auto-learned topic index and a journal of finished runs live in `<agentDir>/memory.db` — one file, never inside the project — and are injected as a `<persistent-memory>` block in the session system prompt, so compaction cannot drop them. `memory_read` works in every stage and every worker; `memory_write` is Execute-only and writes outside the repository. When three runs have finished and an hour has passed, or the journal outgrew its cap, a background pass folds the journal into topics without touching curated memory.
- **`/update-agy` installs or updates the agy CLI** at once, whatever `agy.auto_install`, `agy.auto_update` and the update interval say. One that a package manager installed is left to it: the command shows how, such as `paru -Syu antigravity-cli`, and runs it in the terminal if you agree.
- **Files and long pastes go by reference.** Dropping files or folders on the terminal, pasting their paths, or ctrl+v with copied files puts a marker such as `[File #2: report.pdf]` in the message, and a line above the input says what it stands for; the agent gets the path and reads what it needs. A pasted text over 4,000 bytes or 60 lines becomes `[Pasted text #3: 240 lines]` and is kept in a private temporary file for the agent. Pasting the same thing again puts the text itself in; backspace removes a marker whole. The temporary files are deleted when the session closes, and what a killed session left is deleted when the next one starts; your own files are never touched. The web UI does the same for pasted, dropped and picked files up to 5 MB, and RPC commands `start_run`, `steer` and `follow_up` take `files` as `[{label, path}]` or `[{label, name, content}]`.
- **Frontend work is checked, not just advised.** For tasks about a UI, the harness lists the components and component libraries the project already has and tells every stage and implementer to use them. New UI and redesigns start with a theme and a full component library: such a run cannot skip planning, and a plan that leaves components unaccounted for is sent back. UI changes that nobody looked at are sent back once, to the implementer and to the reviewer, for `browser` screenshots at a desktop and a phone width (`width`, `theme` and `ref` choose what a screenshot shows). The rules are in `internal/workflow/frontend`.
- **Images.** In the terminal UI, ctrl+v pastes an image from the clipboard (wl-paste, xclip, osascript or PowerShell) and a file dropped on the terminal, or a pasted image path, is attached; each shows as `[Image #N]` in the editor and goes with the message while its marker is there. Kitty and Ghostty show the image in the transcript through the kitty graphics protocol's Unicode placeholders; other terminals show a line that names it. Images reach agy and API models as image blocks, `read_file` shows a model an image file, and worker and bridge tools carry images in their results. Images are scaled down to 1568 pixels on their longer side first. A model whose provider refuses an image is remembered as unable to see, and gets a description instead, written by the first model of the `vision` pool with the user's request, the image's text and the tool call that produced it as context; each image is described once per process. Images cannot be screened for secrets as text is. The web UI takes images by paste, drop or its Image button, scaled down in the browser, and shows them and the images tools return in the transcript; RPC commands `start_run`, `steer` and `follow_up` take `images` as `[{mediaType, data}]` with base64 data; the browser tool returns screenshots as images.
- **Instructions and skills, for every model.** One guide gives the primary model of every workflow (in its session prompt, with `read_skill` among its tools) and every worker, coding or ops (through `worker.RunLoop`), the same guidance: the user's standing instructions — for everyone, for one workflow type (`workflow:ops`) or one role (`role:technician`, which covers `technician-linux` and the rest), in every repository or one — the repository's `AGENTS.md` files (or `CLAUDE.md`) from its root down to the working directory, and the skills found in the repository's `.agents/skills` and `.claude/skills`, then `<agent-dir>/skills`, `~/.agents/skills` and `~/.claude/skills`, the first of a name winning. Skills follow the Agent Skills format: the models see each name and description (up to 1024 characters, shortened evenly when the list would pass 8 KiB) and read the rest with `read_skill`; `disable-model-invocation` keeps a skill from the models and `user-invocable: false` from the user, who runs one as `/<name> …`. The user's instructions are added to the harness's prompts and never replace them. What a repository brings itself is someone else's text: before the first message the user is asked once whether it may guide the models, and the answer is kept. `/instructions` edits instructions and changes that answer; `skills.roots` and `skills.enabled` override where skills are found and which may be used.

## RPC Mode

`endmin-cli` with no subcommand writes JSONL on stdio: one complete JSON object per `\n`-terminated line. stdout carries only protocol records, logs go to stderr, and every command accepts an optional `id` that the response repeats.

| Command | Fields | Data |
|---|---|---|
| `start_run` | `text` or `message`, `cwd?`, `addDirs?`, `model?`, `effort?`, `workflowType?` | `{runId}` |
| `abort` | `runId` | `{runId}` |
| `steer` | `runId`, `message`, optional `images` | `{runId}` |
| `follow_up` | `runId`, `message`, optional `images` | `{runId}` |
| `clear_queue` | `runId` | `{steering, followUp}` |
| `set_steering_mode` | `runId`, `mode` | `{runId}` |
| `set_follow_up_mode` | `runId`, `mode` | `{runId}` |
| `permission_response` | `runId`, `requestId`, `optionId?` | `{runId}` |
| `ui_response` | `runId`, `id` or `requestId`, `value?`, `ok?` | `{runId}` |
| `get_state` | `runId?` | one state, or `{runs}` for all |
| `get_runs` | – | `{runs}` |
| `set_model` | `runId`, `model` | `{runId}` |
| `set_effort` | `runId`, `effort` | `{runId}` |
| `get_models` | – | `{models}` |
| `close_run` | `runId` | `{runId}` |
| `shutdown` | – | `{status}` |

`workflowType` on `start_run` is optional. `interactive: true` says the client answers `ui_request` events with `ui_response`; without it every question, change approval and secret prompt is refused at once, and the first message never changes workflow. Runs are a coding workflow feature; an empty value uses the `default.workflow` setting, or `coding` when resuming a legacy run.

The settings commands `get_config`, `set_config`, `unset_config`, `set_secret`, `delete_secret`, `get_model_config` and `set_model_config` work the same way. `prompt` is rejected with `success:false` because there is no raw-prompt path. Malformed JSON yields a `parse` error response without an id and the server keeps serving; EOF on stdin closes all runs and exits.

```json
{"id":"1","type":"response","command":"start_run","success":true,"data":{"runId":"…"}}
{"type":"response","command":"parse","success":false,"error":"Failed to parse command: …"}
{"type":"turn_start","runId":"…","time":"…","data":{…}}
```

Event records are `core.Event` with `runId` on every one. See `core` and `rpc` for the full list of agent and workflow event types.

## Multi-user Web UI (OIDC)

`cmd/endmin-web --oidc-issuer <issuer>` replaces the single-user server with a multi-tenant SaaS front end. endmin-cli implements the Relying Party side of OpenID Connect (authorization code with PKCE S256, state and nonce, ID token, UserInfo, refresh, RP-initiated logout, back-channel and front-channel logout) and never stores passwords.

Required provider URIs, relative to `--external-url`:

- Redirect URI: `/auth/callback`
- Post-logout redirect URI: `/signed-out`
- Back-channel logout URI: `/auth/backchannel-logout` (POST, `logout_token` form field)
- Front-channel logout URI: `/auth/frontchannel-logout` (GET, `iss` and `sid` query parameters)

Flags: `--oidc-issuer`, `--oidc-client-id`, `--oidc-client-secret-file` (or `ENDMIN_OIDC_CLIENT_SECRET`; there is deliberately no plain secret flag), `--external-url`, `--oidc-scopes`, `--oidc-username-claim`, `--oidc-admin-claim`, `--oidc-admin-values`, `--oidc-allowed-claim`, `--oidc-allowed-values`, `--oidc-client-auth`, `--oidc-prompt`, `--oidc-max-age`, `--oidc-acr-values`, `--data-dir`, `--antigravity own|shared|off`, `--antigravity-client-id` (or `ENDMIN_ANTIGRAVITY_CLIENT_ID`), `--antigravity-client-secret-file` (or `ENDMIN_ANTIGRAVITY_CLIENT_SECRET`), `--provider-allow-cidr` (repeatable, or `ENDMIN_PROVIDER_ALLOW_CIDR`), `--secure-cookies` (default true for an https external URL) and `--session-ttl` (default 168h). The settings store still supplies `web.addr`, `log.level`, `web.max_runs` and `agy.path`.

Identity is `issuer` plus `subject`, hashed to the user id. The username comes from `--oidc-username-claim` (default `preferred_username`), then `email`, then `sub`. With an admin claim configured, admin access is claim-driven; without one the first user becomes an administrator and the last cannot be demoted. An allowed claim gates login.

Tenant layout under `<data-dir>` (mode 0700, default `<agent-dir>/tenants`):

```
<data-dir>/accounts.db
<data-dir>/oidc-cookie.key
<data-dir>/users/<user-id>/agent
<data-dir>/users/<user-id>/workspace
<data-dir>/users/<user-id>/home
```

Each tenant gets its own settings database, so model keys and secrets are per user. Tenant subprocesses start from `core.MinimalEnv()` plus HOME/XDG from the tenant home, so operator environment and keys are never inherited.

Antigravity modes: `own` (default) gives each user their own tenant home and agy login; `shared` lets administrators use the operator's existing login, and every other user falls back to `own`; `off` removes the transport entirely, filters Antigravity models out of every catalog and leaves `api` providers.

Provider egress guard: tenant LLM traffic is dialled through a client that refuses loopback, private, link-local (including cloud metadata), CGNAT and multicast targets at connect time, refuses redirects and ignores `HTTP(S)_PROXY`. `--provider-allow-cidr` accepts CIDR prefixes or bare IPs tenants may reach, and a provider `baseURL` that resolves to a blocked address is rejected when the model is saved.

Isolation limits: tenants run under the same OS UID. File tools, browsing and the working directory are confined to the tenant workspace and subprocess environments are scrubbed, but model-issued shell commands are not OS-sandboxed and remain reachable as the operator's user, and the agent web-fetch tool (`fetch_content`) is not yet egress-guarded. Run each tenant under its own UID or in a container if tenants are mutually untrusted, and terminate TLS in front of the service.

## Library API

`core.New` owns configuration. `WithModel` sets the default `provider/id` model and `WithProvider` adds a provider for this process only. `WithoutAntigravity` and `WithoutACP` remove those transports; no option selects a transport, because the model's provider decides it. `StartRun` spawns one long-lived primary agent per run, builds the workflow host and merges agent and workflow events into one `Event` stream.

`Run` exposes `Events`/`Subscribe`, `Steer`, `FollowUp`, `Abort`, `RespondPermission`, `RespondUI`, `SetModel`, `SetEffort`, `State` and `Close`. `Core` exposes `StartRun`, `Run`, `Runs`, `Models` and `Close`. `Extension` (with the optional `PolicyExtension`) contributes event hooks and permission policies. There is no method that sends a raw prompt.

## Testing

```sh
go test ./...
go test -tags acpcheck ./...
ENDMIN_E2E=1 go test ./e2e -run TestAgyResearchTurn -v
```

Everything builds and runs on Linux, macOS and Windows. The only platform-specific inputs are the shell the `bash` tool starts, the IPC transport between the host and the `mcp-bridge` subcommand, and the process-tree primitives:

- **Shell.** `bash` is used when it is on `PATH`; otherwise `pwsh`/`powershell` and finally `cmd.exe`. Set `ENDMIN_SHELL` to pin one, for example `ENDMIN_SHELL="pwsh -NoLogo"`.
- **IPC.** Unix hosts pass a `bridge.sock` path; Windows uses an ephemeral loopback TCP port. Both authenticate the first line with `ENDMIN_BRIDGE_TOKEN`.
- **Process trees.** Unix uses process groups and POSIX signals; Windows uses `CREATE_NEW_PROCESS_GROUP` plus a Job Object with `KILL_ON_JOB_CLOSE`.

`./scripts/lint.sh` is a POSIX shell script. On Windows run the same checks directly in PowerShell or `cmd.exe`:

```powershell
git grep -n -e 'context\.TODO(' -e '<-time\.After(' -- '*.go' ':(exclude)**/testdata/**'
go vet ./...
go test -count=1 -tags acpcheck ./...
go test -count=1 -run 'TestRulesAreEnforced|TestCheckerCatchesFixture' ./internal/lint
staticcheck ./...
errcheck ./...
```

Cross-compile and vet the Windows build from any host:

```sh
GOOS=windows GOARCH=amd64 go build ./...
GOOS=windows GOARCH=amd64 go vet ./...
for pkg in $(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' ./...); do
	GOOS=windows GOARCH=amd64 go test -c -o /dev/null "$pkg"
done
```

Cross-compilation proves the build, but the Win32 paths (Job Objects, `LockFileEx`, `FILE_SHARE_DELETE` compaction, NTFS junctions, `CTRL_BREAK_EVENT`) need a Windows host or a `windows-latest` CI runner to exercise at runtime.

`acp.Conn` borrows rather than copies the inbound line: `params`, `result` and `sessionUpdate` raw bytes handed to handlers are read-only slices of that line and stay valid indefinitely, so a handler that keeps or mutates them must copy first. `acp/types.go` probes at startup whether `encoding/json` still aliases, and `internal/base/borrowcheck_on.go` hashes a borrowed buffer across each synchronous handler call under `-tags acpcheck`, panicking on mutation.

The `e2e` test is opt-in, consumes real `agy` quota and waits up to five minutes for the first Research turn.
