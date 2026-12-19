# Fix Root Causes

- Reproduce the symptom. Vary what might expose it, such as input size, event order or where an operation fails. Check what state survives a failure, retry or replacement.
- For performance problems, measure a representative workload. Follow the largest costs. For memory, distinguish repeated allocations from data that stays live after use.
- Trace the first wrong decision. Guard only against legitimate states. Fix what produced an impossible state. Look for the same fault elsewhere.
- Check the fix against the original case. Keep a regression test or benchmark that exposes the difference. If the cause was hard to see, suggest a cheap signal that would reveal it.
