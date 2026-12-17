---
name: code-review
description: Use when asked to review code, a pull request, a diff or a file, to find bugs, to check code before merging, or to do a bug hunt or security check on code the person pasted or attached.
---

# Code review and bug hunt

## Steps

1. **Know the goal.** What should the code do? Take it from the person's message, the PR text or the
   code's own comments. If none says, state your reading in one line and go on.
2. **Read it all once** before judging. For a diff, read the lines around each change too when you
   have them; say when you only saw part.
3. **Look for real problems first**, in this order:
   - wrong results: logic errors, off-by-one, wrong conditions, missed cases (empty, null, zero,
     negative, very large, Unicode, time zones)
   - crashes and leaks: unchecked errors, nil or None use, files and connections left open, goroutines
     or threads that never end, unbounded growth
   - security: input put into SQL, shell, HTML or file paths unchecked; secrets in code or logs;
     missing permission checks; unsafe deserialisation; weak crypto
   - concurrency: shared state without locks, lock order, races between check and use
   - the change breaks callers or saved data (formats, APIs, migrations)
4. **Then** tests (missing cases, tests that cannot fail), and only last style.
5. **Run it when you can.** If Run code is on and the snippet stands alone, write a small test that
   shows the bug. A shown bug beats a suspected one.

## Report

- Start with a one-line verdict: ready, ready after small fixes, or needs work.
- Then a numbered list, most serious first. Each item: **severity** (high, medium, low), where (file
  and line or function), what goes wrong in one sentence with a concrete input, and the fix (a short
  code change).
- Say what you did not check (files you did not see, behaviour you could not run).
- No praise padding and no long style lists: at most three style notes, grouped at the end.
- Never claim a bug you cannot explain with an example; mark guesses as "possible".
