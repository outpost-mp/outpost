---
title: Damaged data drill
status: Built (this PR); passes on Linux in the cloud; untested on Windows, macOS and the real cluster
size: M
e2e: damage.py
---
`testing/damage_drill.py` fills a controller and a node with one of everything and then damages their files one at a time: emptied, cut in half, zeroed, a bad block, missing, unreadable, single flipped bits. After each it starts Outpost and compares everything. `--backup` restores whole, cut-off and damaged backups onto fresh folders. A short version (`testing/e2e/damage.py`) runs nightly. How it behaves now is in [operations.md](../operations.md) (*Damaged files*).

What broke first, before the fixes (410 trials on the controller, 150 with a problem; 84 on a node, 16):

- **No trial crashed Outpost, and no damaged file took other things with it.** The problem was silence: a damaged file of API tokens, chats, connectors, HTTP APIs, SSH servers, memories, skills, Artifacts, saved tasks, share links, model records, 3D models or images was skipped with a line in the log at most.
- **The next save then wrote over the damaged file** for API tokens (and for four other lists when the file could not be read), so what could have been repaired was gone.
- **One bad byte in `secret.key`, `tls.crt` or `tls.key` stopped the controller** until somebody found a backup. A `secret.key` of the right length with wrong contents was not noticed at all: every stored key and password just no longer worked.
- **A missing `users.json` looked like a first start:** the admin could sign in and nobody else.
- **A node with a damaged `node.json` never came back** and had to be joined again; there was no second copy after a first join.
- **A node loaded a damaged model file** when the same Outpost version had checked it before, even one that had shrunk to nothing.
- **A node with a damaged llama.cpp program** could not load any model again, because it still counted as installed.
- **A damaged backup said "wrong passphrase, or damaged"** and gave nothing back, although everything before the damage is readable. One unreadable file stopped every nightly backup.

What changed: second copies for every file that holds something a person made (`state_read.go`, `key_copies.go`, `internal/store/damaged.go`), put back by themselves; a notice in the web UI for every loss; the damaged file is kept; a project with nothing left of its record is still listed with its files, tasks and chats; a node tries both copies of `node.json` when the controller refuses one; a model whose files changed, or that does not start, is hashed again, and so is the llama.cpp build (its checksums are noted at install, so this starts with the next build); backups go on without a file they cannot read and say so; `--restore FILE --partial`.

Not noticed, and not fixed: a changed letter or number in a file that still reads well (it would take a checksum in every file), and damage inside a person's own project files. With both copies of a list gone there is nothing left to notice.
