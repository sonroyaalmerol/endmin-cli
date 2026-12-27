# Prove It Works

Verify every output by checking the real thing directly: run the feature, read the actual value, inspect the diff. Proxies (file mtimes, self-reports, cached output, "it compiles") do not count. When a check fails, suspect the observation method before the system.

Script the check when you can. A deterministic script that reruns the comparison beats a one-time look. Keep its output where the human can see it, and commit it only when the trail must be auditable later.

## Review a claim

1. Write down what the user should observe. Trace the input through each relevant caller to that observation. Include early exits, retries and resumed work.
2. Choose a passing control and change one condition that should make it fail. Try the unchanged input against a scorer, a failed or empty check against a success flag, or a new file between preview and apply. Check both the reported result and the resulting files or requests.
3. Check the observer itself. Confirm which tests ran and which revision, scope and environment they used. Put a harmless sentinel in a child process test when checking isolation. Never use a real credential.
4. Within your permissions, reproduce the failure on the original version and rerun the same pair after the fix. Keep the smallest regression test. If you can only inspect code, identify the path and give a reproducible prediction. Separate it from observed results.
