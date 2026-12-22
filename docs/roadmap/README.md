# Roadmap items

New roadmap work is recorded here, **one file per item**, named for the work (`docs/roadmap/chat-cluster-tools.md`), not numbered. The numbered table in [../ROADMAP.md](../ROADMAP.md) is frozen: rows 1 to 73 stay as they are, and a PR must not add a row to it (a test fails if it does). Because every item is its own file, two parallel PRs never edit the same line.

## File format

```
---
title: Short feature name
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
checks: lab.check-id, other.check-id
e2e: script.py
stages: smoke
manual: Why nothing automated covers it (needed when there is no check, e2e script or stage)
---
What it does, in the same style the table rows used: behaviour, where the code is, what is untested.
```

- `title`, `status` and `size` (S, M or L) are required. `release` is optional.
- `checks` are ids from `testing/lab_checks/`, `e2e` are scripts in `testing/e2e/`, `stages` are lab stages (`smoke`, `inspect`, `update`, `pool`, `share`, `chaos`, `attack`). With none of the three, `manual` must say why.
- The file name is a lowercase-hyphen slug and is the item's stable id. Do not rename it later; other notes may refer to it. The lab suite runs it with `OUTPOST_LAB_ROWS=<slug>`.
- To change an older numbered row, edit its row in the table (or its note below it) as before; to record a decision, a drop or a follow-up, add or edit an item file.
- `TestRoadmapRowsHaveManifestEntries` (`cmd/outpost/roadmap_manifest_test.go`) checks the front matter and that named checks and scripts exist; `testing/lab_suite.py` reads the same files.
