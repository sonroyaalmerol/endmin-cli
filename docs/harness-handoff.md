# Endmin harness handoff

**This handoff is finished.** Both increments below and the phases that followed are in the tree, in reviewed form. Do not apply the stash. The text stays as a record of the draft and its known defects. For what is left, read the [remaining roadmap](harness-roadmap.md).

The original note follows. Start with shared context budgeting. The checked-in code through `d21e80de` passed CI. The later work is a **local draft with known defects**. Read only the relevant files from the draft and have the implementation worker bring each reviewed change into the current tree. Keep the stash intact.

## Starting point

| Commit | Verified behavior |
| --- | --- |
| `393dea6b` | Compacted tool arguments stay valid JSON. Fallback models use their own windows and retry overflow only after a prompt change. |
| `c67ebf75` | Go checks run again after an embedded input changes. The old memoization description in `docs/development.md` is stale. |
| `d21e80de` | Native implementation workers require fresh checks across edits, commands, repeated submissions, retries and fallback. |

The last change still parses check reports. ACP-only workers have a separate path. Git snapshots miss ignored files, and a check that silently rewrites sources can resemble a check writing a report. Preserve the existing safeguards when adding structured results.

## Read the draft without applying it

The local stash was made from `d21e80de6da75383f399f43d347fb749d7d1998d`. Its position in the stash list can change. Use these object IDs with `git_inspect`. The first contains the tracked versions of 64 changed files. The second contains 14 new files, including the shared packages and their tests.

```json
{"action":"file","ref":"df2ee4614054cd5a449d3ba863edf113b74d014e","paths":["internal/llm/toolloop/loop.go"]}
```

```json
{"action":"file","ref":"b1bb70f5428b5d63996494df67c78e9a7541cbd1","paths":["internal/llm/contextbudget/compact.go"]}
```

For a read-only inventory from the repository root, the equivalent Git commands are

```sh
git status --short --branch
git diff --name-status d21e80de df2ee4614054cd5a449d3ba863edf113b74d014e
git ls-tree -r --name-only b1bb70f5428b5d63996494df67c78e9a7541cbd1
git stash show --include-untracked --stat df2ee4614054cd5a449d3ba863edf113b74d014e
```

A fresh clone will generally lack both stash objects. If either is missing, work from the acceptance tests below and the [remaining roadmap](harness-roadmap.md). The original design review is local to the operator at `~/endmin-harness-review.md`. Its line numbers predate Phase 1. No temporary logs or previous chat are required.

Do not pop the stash or apply all 78 files together. The draft contains a deletion bug and a broken test build. Endmin also excludes files already dirty at run start from its automatic commits. Compare each draft with the current tree and preserve intervening edits. Split the two unrelated hunks in `docs/development.md` between working context and edit snapshots.

## First increment — shared budgets and recoverable compaction

Use the new `internal/llm/contextbudget/` package, then compare the tracked changes in `internal/agent/api.go`, `internal/agent/inprocess/`, `internal/agent/integration/cache_test.go`, `internal/llm/client.go` and `internal/llm/toolloop/{loop,loop_test,history_test}.go`. Preserve explicit worker byte limits, model metadata, provider calibration, schema costs, overflow recovery, tool pairings and the latest corrections.

Resolve these findings before accepting the draft.

1. In `dropExcessUserMessages`, stop when the history fits. Drop eligible messages oldest first. A temporary probe kept only 11 of 12 user turns. Recreate it with one system message, twelve 180-byte user messages, five read call/result pairs with 8 KiB outputs except the last result of `ok`, and a 4,000-byte target. Count actual user turns separately from the compaction note.
2. In `session.run`, include growth from new results and steering since the last reported usage. Compare with the worker's `Calibration.Grown`. Test a large tool batch crossing the watermark before the next call.
3. Share the Phase 1 JSON argument clipping code with workers. The draft worker policy omits `ClipArguments`. Test a large write in the newest turn, JSON validity, IDs, paths, bounded size and retrieval. Screen material before spilling. Report unrecoverable images honestly.
4. Exercise a failed `run_program` through a real session and verify that failure evidence gets priority. Test both sides of the reply reserve threshold and a worker where only `MaxTokens` triggers compaction. Keep private helpers private.
5. Fix lint R2 in `writeTranscript`. Use the project's text buffer or handle write errors.

## Second increment — working context

Inspect `internal/workflow/working/`, `core/internal/standing/`, the workflow store, coding plan and handoff code, and the host reminder path in `core/workflow.go`. Derive bounded context from existing run records. Verify restart, recovery, model switch and one reinjection per compaction.

- Test both orders of steering and saved overrides. An old Plan correction must not override a newer Execute correction when Plan is entered again. Distinguish attempts or merge by reliable chronology.
- Replace the draft's single `State.PlanApproved` counter with actual approvals. Starting at step 3 must leave skipped step 2 pending. Repeating step 1 must preserve later approvals. Invalidate approvals on plan replacement.
- Test an agy tool result over 9,000 bytes. The reminder must reach the first page before it is counted as delivered. Check isolation between stages and runs.
- Add required package descriptions for `working` and `standing`. Fix unchecked writes in `working.Render`.

## Verification and commits

Use the normal Research, Design, Plan and Execute workflow. Keep each increment independently buildable. Have a separate reviewer check each pass, demonstrate the regressions against the old behavior, and leave commits to Endmin's normal Execute handoff. Use one cohesive commit per change with no model attribution or co-author trailers. No push was requested.

Run relevant package tests as you go. These commands apply after bringing in the corresponding packages.

```sh
go test -count=1 ./internal/llm/contextbudget ./internal/llm/toolloop ./internal/agent/...
go test -count=1 ./internal/workflow/... ./core/...
go test -count=1 ./internal/lint
git diff --check
GOFLAGS=-p=6 task ci
./endmin version
```

Run full CI once at a time with the default temporary directory. Overlapping suites filled the 16 GiB tmpfs. Relocating test executables under the home cache changed Endmin's sandbox decisions. The Phase 1 run passed with the command above. A cancellation test, `TestPromptDoesNotFailOverWhenCancelled`, also failed intermittently with the original agent under `-race`. Investigate recurring failures before attributing them to that baseline.

Continue with the [remaining roadmap](harness-roadmap.md) after both increments pass.
