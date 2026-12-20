# Fix Root Causes

- Reproduce the symptom. Vary what might expose it, such as input size, event order or where an operation fails. Check what state survives a failure, retry or replacement.
- For performance work, identify the project’s benchmark runner, build targets and representative inputs. Before changing production code, save a baseline for each requested metric. If a benchmark is missing, add one and run it on the original implementation first.
- Profile CPU, allocations and retained memory separately where relevant. Follow the largest cost. Check common paths and boundaries such as long sessions, large inputs, eviction and cancellation. Verify ownership and concurrency before reusing buffers.
- Repeat samples under comparable load with the same inputs, toolchain and settings. Keep timing runs separate from profiling and concurrent builds. Report units, changes and uncertainty. A passing command with no matching samples proves nothing about performance.
- Measure the exact artifact people use. Compare release builds with release builds and local builds with local builds. Account for changed flags, symbols, compression, dependencies and features. Smoke-test the result and disclose tradeoffs.
- Trace the first wrong decision. Guard only against legitimate states. Fix what produced an impossible state. Look for the same fault elsewhere.
- Check the fix against the original case. Keep a regression test or benchmark that exposes the difference. If the cause was hard to see, suggest a cheap signal that would reveal it.
