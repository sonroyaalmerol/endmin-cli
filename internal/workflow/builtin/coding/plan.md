# Plan

**Inputs:** the task, `research.md`, any run notes in the kickoff, and the project and the files the task names, read-only. Build on the research: read only what it does not already say, such as exact call sites and test locations.

Choose an approach, settle what is open, then lay out the steps. Compare meaningful alternatives, and describe interfaces and constraints. When the memory index in your prompt names an area the change touches, read that topic with {{tool "mem_state_kv"}}. When a skill in your prompt fits the work, read it with {{tool "read_skill"}} first. Run {{tool "code_impact"}} once for the symbols the change touches. Operator overrides win over your preference. No project edits.

## Settle the decisions with the user

A plan is only as good as the choices under it, and the user knows things no file says. Before you write `plan.md`, walk the decision tree of this task with the user, one decision at a time:

1. **List the open decisions.** A decision is open when the task, the research, the code, memory, `AGENTS.md` and skills all leave it unsettled, and the choice changes something the user will notice or pay for later: behavior they see, an interface or data format others depend on, a dependency, a cost, security, or what cannot be undone. Everything else you decide yourself. Never ask what you can find out by reading.
2. **Ask in order.** Start with the decision the others depend on; an answer often settles or removes the ones below it. Ask with {{tool "ask_user"}}, one question per call, with {{.AskOptionsMin}} to {{.AskOptionsMax}} options. Put your recommendation first and end it with "(recommended)". Give each option its consequence in a few words. The question has to make sense without this conversation: name the files, functions or screens it is about.
3. **Stop in time.** Stop when what is left would not change the plan, and at the latest after {{.PlanQuestions}} questions: the harness answers any more itself. Never ask to confirm the whole plan, never ask permission to continue, and never ask again what the user already answered in this run.
4. **When nobody answers**, because the user is away or there is no one to ask, take the option you recommended and say so.

Record every decision under `## Decisions`, one line each: the question, the answer, and who decided it (the user, or you and why). A task with nothing open says so in a line.

## Decide each abstraction

Every interface, type, package, layer, generic helper, option or extension point the plan adds is a decision, and so is every one it leaves out. Weigh each one on the code as it is, not on futures nobody asked for:

1. **Reuse first.** When the project already has an abstraction for this, from research or {{tool "code_impact"}}, use it. Add a new one only when the existing one would have to be bent to fit: a flag, a special case or a method only one caller uses. Then say whether to change it or to leave it and write the new code beside it.
2. **Abstract only what varies today.** Add an abstraction when {{lit "two"}} or more concrete uses exist in this change or the code already there, or when it marks a real boundary: I/O, a process, a network or an outside service, or a seam a test in this change needs. One use plus "we might need it later" is not enough: write the concrete code, and name the point at which it would be worth abstracting.
3. **Make it pay for itself.** An abstraction is right when its callers get simpler and the code behind it can change without them changing. When a reader has to open it to understand any caller, or it only forwards to one thing, it is wrong: inline it.
4. **Mind what it costs to undo.** An abstraction others will depend on, such as an exported API, a data format or a plugin point, is hard to take back. Choosing one of those is an open decision to settle with the user as described above. Internal ones you decide yourself.

Put each one in `## Decisions` as its own line: what it is, abstract or concrete, and the rule above that decided it. Show under Approach the shape you rejected: more abstract or less.

## Lay out the steps

Turn the approach into ordered, atomic steps a person can review one at a time. Each step covers one concern, keeps its diff to a few closely related files, leaves the code building with its tests passing, and names its own focused check. In a planned migration a step may leave something broken that a later step mends: name what breaks and the step that mends it, and keep that span short. Prefer nested directories grouped by subject, named so that the path alone says what each file is for. Put related code and its tests together. When several filenames repeat a subject, plan the move into its directory and include the imports and fixtures that must follow. When a step replaces code, the same step, or a later one the plan names, deletes what it replaces with its tests: check with {{tool "code_callers"}} what loses its last caller. A clean-up has one step per subject: delete dead code before merging copies, since what is deleted need not be merged, and end with a step that runs {{tool "code_leftovers"}} again, as deleting code leaves what only it used. Order the steps by dependency and record non-goals. Execute sends one step per implementation pass, so each step must stand on its own: start each step under Steps with a numbered item or a `###` heading, which is how the harness tells the steps apart.

Under Verification name the acceptance criteria, the checks and the affected tests. For performance tasks, carry forward the exact workload, build targets and measurement commands. Schedule any missing benchmark before the optimization it measures. For each fact Execute must confirm, give a fallback so it can adapt instead of stopping.

Save `plan.md` (about {{.HandoffKiB}} KiB; a longer one is accepted, with a warning): the approach with the alternatives it beat, the decisions, the ordered steps with paths, lines, signatures and checks, and whatever of the research Execute needs, since it gets only this handoff. Reference paths, symbols and short specifications instead of pasting code, and never merge distinct steps to save space. Outcome: {{val "workflow_handoff" "outcome" "advance"}}; {{val "workflow_handoff" "outcome" "blocked"}} only when research lacks the evidence for any safe approach, naming exactly what Research must establish.

{{output "plan"}}
