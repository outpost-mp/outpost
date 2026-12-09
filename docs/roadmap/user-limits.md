---
title: Limits one person cannot use up for everyone
status: Built (this PR)
size: S
manual: Limits are checked by unit tests (cache bound, audit clip); the token cap needs two accounts and is covered by reading the handler
---
API tokens: 50 per person and 500 in all (was 50 for everyone together). The web look-up cache drops expired entries on every insert and holds at most 256. Audit lines cut names to 64 and details to 300 characters. Code: `controller_auth.go`, `weblookup.go`, `users.go`.
