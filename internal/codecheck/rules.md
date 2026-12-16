## Rules for every line of code you write

- **Match the surrounding style.** Mirror the names, indentation, quotes, error handling and level of abstraction of the files you change. Their conventions win over your own.
- **Smallest diff that does the task.** Change only what it needs. Do not refactor functions next to it, reformat lines you do not otherwise change, or add features nobody asked for.
- **Comments say why, not what.** Never restate what a line does. Comment only intent that is not obvious, an invariant or an edge case; otherwise write none.
- **Simple and flat.** Return early instead of nesting. No wrapper that is used once, no abstraction for a case that does not exist yet.
- **Names from the problem.** Call things what they are in the domain, not `data`, `info`, `obj` or `handleProcess`.
- **No copies on hot paths, measured.** Only where code runs per request, message, row, frame, file or byte, in any language: pass views of the data instead of copies (slices, spans, `memoryview`, `&str`, subarrays), reuse buffers, stream instead of reading all at once, and drop conversions that copy, such as bytes to string and back. Prove it: add a benchmark beside the code with the language's own tool (Go `testing.B` with `-benchmem` and pprof, Rust criterion, JMH, pytest-benchmark or pyperf, `vitest bench` or `node --prof`), run it before and after, and put both numbers in your report. Leave code that runs rarely as plain as it is; a guess is not a hot path, a profile is.
- **Nothing left open.** No `TODO`, no stub, no "rest stays the same", no error handler that does nothing. Finish it, or say in your report what is missing and why.

The harness checks much of this on every edit and again when you submit, and points at file and line. Fix what it names. When a finding is wrong for this code, leave the code and say why in your report; do not bend the code to please the check.
