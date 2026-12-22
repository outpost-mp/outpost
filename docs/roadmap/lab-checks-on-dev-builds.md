---
title: Lab checks on dev builds, and certificate pin required
status: Built (this PR); lab run on the real cluster pending
size: S
manual: This is the lab's own wiring; it is proved by the Gitea run itself and by lab/features appearing on a dev commit.
---
The Gitea lab workflow now also starts when the mirror syncs a new `dev` commit (read-only stages `smoke,inspect,features`, tiers read and account) and marks the dev commit the controller runs with the GitHub status `lab/features` (success or failure; report only, promotion is not gated by it). `testing/lab_status.py` posts it.

The lab scripts (`lab_smoke.py`, `lab_assume.py`, `lab_status.py`, `prompt_eval.py`) no longer send the token or admin password to an https controller whose certificate they cannot check: without `OUTPOST_LAB_FINGERPRINT` they stop and print the fingerprint they saw. `OUTPOST_LAB_INSECURE=1` skips this for a throwaway rig (the local e2e rig sets it). Fixes review item F-6 (improvements REL-2 and OPEN-2).

Untested: a real Gitea push trigger on a mirror sync (depends on the Gitea version) and any run on the real cluster. Changing `.gitea/workflows/lab.yml` may need a hand-promotion PR.

**Changed 2026-12-22:** the start on every `dev` sync was removed, see `lab-no-run-on-sync.md`. The nightly and hand-started runs still post `lab/features`.
