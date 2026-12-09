---
title: Small review leftovers (spend owner, quoting, locks, connector key cap)
status: Built (this PR); the chat.go item follows once FIX-4 is in dev
size: S
manual: Internal fixes covered by unit tests; nothing on the real cluster changes visibly except a plain account's Spending page keeping deleted tasks' cost.
---
OPEN-9, OPEN-10 and OPEN-12 of the 2026-12-09 improvements list (Fable review items P2-7, P2-15, P2-19, M-6).

- **Spending by owner (`spend.go`):** each ledger entry for a task now stores its owner, so a plain account's Spending page still counts the cost of a task they deleted. Entries made before this change have no owner and keep the old rule (counted only while the task exists). Cloud chat and project-chat calls still carry no owner, so a plain account does not see them (unchanged).
- **Best-of-N syntax check (`bestofn.go`):** file names are single-quoted (`shellQuote`) so `$(` or a backtick in a name is not run. On Windows (cmd or PowerShell, no one quoting fits both) a name with a shell character is left unchecked and the candidate stays. Windows untested.
- **Artifacts (`stash.go`, `stash_project.go`, `stash_chunk.go`):** indexing no longer adds passages for a resource removed while it was being embedded; two requests at once make one collection per project (`projectStashMu`); the paragraph-split regular expression is compiled once.
- **Lock test (`lockcheck_test.go`):** new rule list `lockCheckNever`: never take a `Stash.mu` while holding `c.mu` (the Artifacts lock comes first, via `stashStatusLocked` and `embedModel`).
- **Connector keys (`userprefs.go`):** at most 200 `mcp:` "Always allow" keys per person (was 400 counting the built-in action kinds too); the built-in kinds are not counted against it.
- Already fixed before this PR and left alone: the CLI download had no 60 s limit (`downloadFiles` uses its own client).
- Not in this PR: `chat.go` `handleListChats` runs `ensureMainChat` before the access check (waiting on FIX-4 to merge into dev).
