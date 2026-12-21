---
title: Second lab cluster target in the Gitea workflow
status: Built (this PR); first lab2 run pending
size: S
manual: This is the lab's own wiring; it is proved by a Gitea run started with cluster lab2 against the second cluster.
---
The Gitea lab workflow (`.gitea/workflows/lab.yml`) gets a `cluster` input: `main` (default, the `OUTPOST_LAB_*` secrets) or `lab2` (the `OUTPOST_LAB2_*` secrets). The second cluster is a separate controller with its own CPU node, used for disruptive runs such as update drills, reliability chaos tests and full button passes, so the main cluster keeps its GPU and model work.

Safety: a first step stops the run when the input is anything else or when a lab2 secret (URL, token, fingerprint) is missing, and each value is picked so a lab2 run can never be handed a main-cluster secret, the admin password included. Lab2 runs post no GitHub statuses (`lab/update`, `lab/features`), so promotion still depends on the main cluster. Scheduled and push runs always use `main`. Setup is in `testing/LAB.md`, step 3.

Untested: the Gitea expression handling of the input (checked only as valid YAML), and any run against a second cluster.
