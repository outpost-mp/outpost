---
title: Mutation testing, and tests for what it found
status: Built (this PR); runs on the build machine only
size: L
release: 1.5
manual: Go unit tests, and a tool that is run by hand (testing/mutate); nothing here needs the cluster
---
Tests for the tests. `testing/mutate` breaks the code on purpose in about 66,000 small ways (a condition always true, a boundary moved by one, a check left out, a statement removed, an error swallowed), one at a time, and lists the breaks that no test notices. How to run it, and why only on a machine that can be thrown away, is in `testing/README.md` ("Mutation testing"). It is not part of CI.

The first round (December 2026) tried about 9,400 breaks in the risky areas (sign-in and accounts, the link between controller and nodes, pooling, copies between nodes, updates and rollback, backups, certificates, the sandbox, local-only mode, encrypted chat caches) and 6,000 picked at random from everything. Of the random ones, 45% were noticed before and 47% after: the new tests are aimed, not spread.

New tests, by what would have gone wrong unseen:

- **Accounts and sign-in** (`accounts_gaps_test.go`): lockout, sessions, tokens, invite links, who may call what.
- **Controller and node link** (`node_link_gaps_test.go`): join codes, first messages, reconnects, how jobs end, numbers out of range.
- **Pooling and copies between nodes** (`pool_gaps_test.go`, `transfer/gaps_test.go`): when a pool is started again, refusals, helpers let go in order, bad or odd peers, expired grants.
- **Updates, rollback, pausing, backups** (`update_gaps_test.go`, `internal/store/backup_gaps_test.go`): which version is chosen, copies that cannot be trusted, checksums, a full disk, damaged backups, files that would land outside the folder.
- **What outsiders can reach** (`outside_gaps_test.go`): share links, connector sign-in (OAuth), workspace names, chat cache files.
- **Sandbox, local-only mode, node lock** (`internal/sandbox/gaps_linux_test.go`, `internal/netguard/gaps_test.go`, `internal/platform/nodelock_test.go`): refusing what the kernel cannot enforce, the fallback without network namespaces, no proxy in local-only mode, two nodes on one folder.
- **From the random sample** (`sample_gaps_test.go`): text from outside marks an answer, changes survive a restart, deleting removes the files, a failed command or build never looks like a pass, one person's data stays out of another's view.

One bug was found and fixed: the time a share link was last opened was written to disk one view late, so after a restart a link opened once showed as never used (`shareLookup` in `taskshare.go`). One loop of the pool keeper was split into `poolKeeperPass` so that a test can call it; its behaviour is the same.

Not covered: most of what is still unnoticed is outside the risky areas (document readers, model tuning, the command line client, texts and sort orders), and the code that only runs on Windows and macOS was not broken at all, because the tool runs on Linux.
