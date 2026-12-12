---
title: Sign-in lockout per name, not per address
status: Built (this PR); unit tests; not tried on the real cluster
size: S
release: 1.5
manual: Covered by unit tests (TestLoginLockoutPerName); a lab check would have to lock a real account on the cluster for 15 minutes.
---
Mark's ask on the 2026-12-12 run-through ("can you lock out just that user?"). Ten wrong passwords used to block the whole address for 15 minutes, so one person's typos locked out everyone behind the same router or reverse proxy. Now ten wrong passwords for one name block only that name at that address. The lock is never by name alone, because then anyone could lock a person out from elsewhere just by typing their name. A higher limit of 30 failed sign-ins per address, whatever the names, still blocks the address, so guessing across many names is stopped; a good sign-in clears only its own name's count. First-run setup and invite links keep their own count of 10 per address. The count is kept per account, so other spellings of a name (and the first admin with or without a name) share it; names that belong to nobody share one count per address, and what was typed is not kept. A sign-in is counted before its password is checked and taken back when it is right, so attempts sent side by side cannot slip past the limit. Settings → Sign-in security shows who is blocked as "name at address". Code: `loginKeyLocked`, `attemptKey`, `lockoutLimit` in `cmd/outpost/controller_auth.go`. One Opus review of the diff; its findings are built in.
