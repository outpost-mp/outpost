---
title: Roadmap items as named files
status: Built (this PR)
size: S
manual: Process and test change only; covered by the Go test TestRoadmapRowsHaveManifestEntries
---
Parallel PRs kept conflicting because each appended a numbered row to the same place in `docs/ROADMAP.md` and to `testing/features/manifest.json`. New work is now one file per item in `docs/roadmap/<slug>.md`, with the test mapping in its front matter; the numbered table and the old manifest are frozen at rows 1 to 73. `roadmap_manifest_test.go` and `testing/lab_suite.py` read both. See [README.md](README.md).
