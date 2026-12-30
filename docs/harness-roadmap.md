# Remaining harness roadmap

The earlier phases are in the tree: shared budgets, recoverable compaction, working context, structured and focused checks, mutation evidence, narrow worker briefs, transactional edits, deferred search, semantic code services, sourced memory, temporary warnings, scope escalation, run reports and scripted evaluations. [Development](development.md) describes how they work. What is left needs measurements from real runs before anyone writes code, except where an entry records what they showed.

- **Measure before tuning.** A comparison on DeepSeek V4.1 Flash found no saving from the changes to context and history. It ran the live evaluations 48 times on each side of the changes. Each side included 12 long sessions. In those sessions, compactions fell from 1.1 to 0.2 a run. Uncached input rose by 14% (95% interval -1% to +35%), and output rose by 31% (+4% to +67%). Both builds solved nearly every task, except where a harness bug, fixed since, refused finished Python work. A later comparison on the same model ran the long session 7 times with stale reads retired and 7 times with them kept. All 14 runs finished and passed, and none read a file again after a compaction. The table below lists each run. Retiring averaged 33 turns, 44 tool calls, 49,378 uncached input tokens, 7,013 output tokens, $0.0129 and no compactions. Keeping averaged 27 turns, 38 tool calls, 57,557 uncached input tokens, 5,218 output tokens, $0.0132 and 1.4 compactions. The runs of the two sides overlap on turns, tokens and cost, so retirement stays on. `-keep-stale-reads` turns it off for a live evaluation of another model. A comparison before that one agreed, with 10 completed runs retired and 9 kept. Its two 8-run commands hit the time limit after 7 and 6 results, so its means cover completed runs only and may be biased. Keep the section sizes of the working context as they are until the numbers favor others.

  | Stale reads | Turns | Tool calls | Tool errors | Uncached input | Output | Cost | Compactions, message tokens before and after |
  |---|---|---|---|---|---|---|---|
  | Retired | 37 | 45 | 1 | 51,547 | 6,286 | $0.0127 | 0 |
  | Retired | 32 | 62 | 2 | 55,530 | 8,962 | $0.0152 | 0 |
  | Retired | 29 | 47 | 2 | 51,692 | 6,468 | $0.0127 | 0 |
  | Retired | 41 | 44 | 0 | 53,953 | 9,825 | $0.0159 | 0 |
  | Retired | 37 | 36 | 0 | 58,792 | 5,256 | $0.0134 | 0 |
  | Retired | 21 | 35 | 0 | 24,498 | 5,867 | $0.0082 | 0 |
  | Retired | 35 | 37 | 1 | 49,631 | 6,429 | $0.0124 | 0 |
  | Kept | 23 | 39 | 1 | 43,593 | 5,784 | $0.0112 | 1: 24,046 and 7,777 |
  | Kept | 31 | 32 | 0 | 71,258 | 4,705 | $0.0152 | 2: 18,704 and 9,895, then 19,692 and 8,105 |
  | Kept | 29 | 42 | 0 | 69,203 | 5,846 | $0.0154 | 2: 20,125 and 9,158, then 19,053 and 9,585 |
  | Kept | 26 | 36 | 0 | 51,450 | 4,131 | $0.0117 | 1: 21,246 and 9,618 |
  | Kept | 28 | 38 | 0 | 45,584 | 5,888 | $0.0118 | 1: 19,633 and 7,781 |
  | Kept | 30 | 41 | 0 | 69,286 | 6,080 | $0.0156 | 2: 20,992 and 10,309, then 20,228 and 10,038 |
  | Kept | 22 | 37 | 1 | 52,527 | 4,093 | $0.0116 | 1: 21,259 and 9,799 |

- **Compaction triggers.** All 10 compactions in the table had the trigger `loop_budget`. An earlier control run had 3 compactions, 40 turns and 19 tool errors, and its cause is unknown. It ran before two fixes: the read-only sandbox refused writes to `/dev/null`, and `run_script` failed in evaluations. Temporary logging in some of the 14 runs checked the possible causes.
  - `Budget.Fits` added no compaction. The tool loop calls it only after one.
  - `BudgetReply` reserved 0 output tokens, so the limit was 80% of the 40,000 token window. The 3 logged triggers had 33,098 to 34,797 tokens against that limit of 32,000.
  - `Calibration.Rescaled` ran 10 times after edits in 2 runs. Its new estimate of the shorter history was between 661 tokens below and 176 tokens above the estimate without rescaling. Neither run compacted.
  - Tool errors are not needed for a compaction. The 14 runs had 8 errors in 571 tool calls, and 5 runs without an error compacted. These runs cannot show what 19 errors would add.
- **What each part of the coding workflow earns.** The evaluation on replayed commits compares the whole workflow with runs that skip Design and Plan, skip the review of each pass, or use one model. A first live comparison was stopped after 17 runs on 3 small tasks, with DeepSeek V4 Pro leading and V4.1 Flash implementing. The hidden tests passed after every run, so it shows only cost. Without one run that looped in review until its time cap, for a bug fixed since, the averages for each run were:

  | Variant | Runs | Cost at list price | Time |
  |---|---|---|---|
  | Full workflow | 5 | $0.16 | 5m30s |
  | No Design and Plan | 5 | $0.08 | 3m |
  | No review of each pass | 3 | $0.13 | 4m30s |
  | One model | 3 | $0.25 | 5m55s |

  Some runs shared the machine with others, so the times are rough. Design and Plan are one stage since: all 49 Design handoffs on record were accepted as they were, and each stage opens a session that reads the task again. The merged stage keeps the questions to the user, the recorded decisions and the steps. Whether planning or pass reviews make harder tasks succeed is still open. History gives one hint: of 196 pass reviews, 30 of the 63 that covered at most 2 edits were sent back, and 6 of those had a high-severity finding. Small passes therefore keep their review.
- **Refusals.** Metrics hold the reason of every refused call, submission and handoff since December 29, 2026. Before that, the most common refusal of `break_check` was a project with several test runners (329 of 377 errors). The tool now takes the runner of the file's language. The reasons behind 315 refused worker reports are not known; `endmin metrics insights` shows them for newer runs.
- **Shared discovery between workers.** Scouts and reviewers reuse the answer of a read-only tool while the tree is unchanged. Implementers do not, and past runs say they need not: in the 34 recorded runs with implementers, a tenth of the text they read had been read by a scout, and 33 of their 35,493 lookups repeated a call of a scout with the same answer. Another implementer had read nearly half of it, but each needs that text in its own context to edit it.
- **Type and call hierarchies.** Callers, callees, implementations and call paths cover both today. Asking the language server for its own hierarchies helps only where the static graph lacks the edges.
- **Lock files.** Dependency inspection names the pnpm, Yarn, Bun, Pipenv, Bundler and Composer lock files it finds without reading them.

Use the existing workflow store, graph, check recorder, spill storage and metrics. Avoid a second task database, an independent verification framework, automatic model summaries on every compaction or an increase in default worker concurrency.
