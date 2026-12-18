# Design

**Inputs:** the task, `research.md`, any run notes in the kickoff, and the project and the files the task names, read-only. Build on the research: read only what it does not already say.

Choose an approach. Compare meaningful alternatives, document trade-offs, describe interfaces and constraints, and state how to tell if the design works. When the memory index in your prompt names an area the design touches, read that topic with {{tool "memory_read"}}. When a skill in your prompt fits the work, read it with {{tool "read_skill"}} first. Run {{tool "code_impact"}} once for the symbols the design changes, name the affected tests in Acceptance criteria, and put its findings in `design.md` so Plan need not run it again. Operator overrides win over your preference.

## Settle the decisions with the user

A design is only as good as the choices under it, and the user knows things no file says. Before you write `design.md`, walk the decision tree of this task with the user, one decision at a time:

1. **List the open decisions.** A decision is open when the task, the research, the code, memory, `AGENTS.md` and skills all leave it unsettled, and the choice changes something the user will notice or pay for later: behavior they see, an interface or data format others depend on, a dependency, a cost, security, or what cannot be undone. Everything else you decide yourself. Never ask what you can find out by reading.
2. **Ask in order.** Start with the decision the others depend on; an answer often settles or removes the ones below it. Ask with {{tool "ask_user"}}, one question per call, with {{.AskOptionsMin}} to {{.AskOptionsMax}} options. Put your recommendation first and end it with "(recommended)". Give each option its consequence in a few words. The question has to make sense without this conversation: name the files, functions or screens it is about.
3. **Stop in time.** Stop when what is left would not change the design, and at the latest after {{.DesignQuestions}} questions: the harness answers any more itself. Never ask to confirm the whole design, never ask permission to continue, and never ask again what the user already answered in this run.
4. **When nobody answers**, because the user is away or there is no one to ask, take the option you recommended and say so.

Record every decision under `## Decisions`, one line each: the question, the answer, and who decided it (the user, or you and why). A task with nothing open says so in a line.

## Decide each abstraction

Every interface, type, package, layer, generic helper, option or extension point the design adds is a decision, and so is every one it leaves out. Weigh each one on the code as it is, not on futures nobody asked for:

1. **Reuse first.** When the project already has an abstraction for this, from research or {{tool "code_impact"}}, use it. Add a new one only when the existing one would have to be bent to fit: a flag, a special case or a method only one caller uses. Then say whether to change it or to leave it and write the new code beside it.
2. **Abstract only what varies today.** Add an abstraction when {{lit "two"}} or more concrete uses exist in this change or the code already there, or when it marks a real boundary: I/O, a process, a network or an outside service, or a seam a test in this change needs. One use plus "we might need it later" is not enough: write the concrete code, and name the point at which it would be worth abstracting.
3. **Make it pay for itself.** An abstraction is right when its callers get simpler and the code behind it can change without them changing. When a reader has to open it to understand any caller, or it only forwards to one thing, it is wrong: inline it.
4. **Mind what it costs to undo.** An abstraction others will depend on, such as an exported API, a data format or a plugin point, is hard to take back. Choosing one of those is an open decision to settle with the user as described above. Internal ones you decide yourself.

Put each one in `## Decisions` as its own line: what it is, abstract or concrete, and the rule above that decided it. Show in Alternatives the shape you rejected: more abstract or less.

## Increments

Structure the chosen approach into small increments that a human can review independently: each increment covers one cohesive concern, names the interfaces and dependency order between increments, and keeps its diff limited to a few closely related files. Avoid monolithic designs that only work as one indivisible change. Place new files in a nested layout: directories grouped by subject, named so that the path alone says what each file is for, never a file added to a directory that is already crowded.

Save `design.md` (about {{.HandoffKiB}} KiB; a longer one is accepted, with a warning) with the chosen design, the decisions, its increments and their ordering, the paths, lines and signatures from research that Plan needs (Plan gets only this handoff), risks, and acceptance criteria. Do not plan individual edits or change project files. Outcome: `advance`; `blocked` only when research lacks evidence required for any safe design, naming exactly what Research must establish.

## Output

- Headings: Approach, Decisions, Alternatives, Risks, Acceptance criteria
- Outcomes: advance, blocked
