# Layout by Subject

A path is the first thing anyone reads of a file. Lay the project out so that a path, read from the root down, says what the code is for and what it belongs to.

- Nest by subject. Give a subject its own directory, package and tests when its directory grows crowded. Several files that share the first word of their names are one such subject. The code check says when a directory is crowded. A large utility package holds several subjects, so split it the same way.
- Name a directory for what its code is about, and give the package inside it the same name. Names such as `utils`, `helpers`, `common` or `misc` say nothing. A child does not repeat the name of its parent, so write `auth/github` and not `auth/authgithub`. Never put an `internal` directory inside another one.
- Choose names that read well where callers use them. Write `scratch.Dir` and not `scratch.ScratchDir`. Callers often use names such as `store` or `text` for local variables. A package with that name forces each of them to rename one.
- Make as little public as you can. Everything goes behind the language's private boundary, such as `internal/` in Go, unless code outside the project is meant to use it. Then that code gets one entry point.
- Keep one copy of each thing. Shared test fakes live in one test support package. Packages that do the same job become one.
- Tests sit beside the code they test. Tests that drive a public API from outside go in an `integration` directory beside that API.
- Split platform code by subject first and by platform second. Every split file keeps its build constraint.
- Dependencies point one way, from features down to foundations. Write that rule into a test the build runs, so a wrong import fails at once.
- Documentation explains how the tree is organized and points at each package's own description. It does not list files or paths, because those go stale with the next move.
- Move code in small steps. Each step builds and passes its tests, and each is a commit of its own.

Signs that you skipped this: a directory that keeps growing, a file named `helpers` or `common`, and a document that names a missing file.
