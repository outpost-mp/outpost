---
title: Lab checks for the December features that had none
status: Built (this PR); the write and live checks not yet run on the real cluster
size: S
release: 1.5
stages: inspect
checks: core.metrics, core.versions-match, core.background-skills, security.saved-secrets-hidden, admin.ssh-server-hostkey, admin.http-api-self, live.background-notes
---
A sweep on 2026-12-21 of the roadmap items with no lab check (only e2e scripts on the stub rig, or nothing) found several features that only the real cluster can prove. This item adds checks for them to the Gitea lab features stage (`testing/lab_checks/recent.py`):

- `core.metrics` (read): `GET /metrics` answers in the Prometheus format with the controller's version and the same number of nodes online as `/api/state` (item prometheus-metrics had no check).
- `core.versions-match` (read): after an update every online node should run the controller's version. A node on another version is a warning; the check fails when a node's last update failed or no online node runs the controller's version (an update that broke the nodes). Nightly runs now say how far each node lags.
- `core.background-skills` (read): the background skills list answers with the built-in ones and their on/off state (item background-skills had no check).
- `security.saved-secrets-hidden` (read, needs the admin password secret): saved SSH servers and HTTP APIs list without passwords, keys or tokens, and an API token cannot reach the HTTP APIs.
- `admin.ssh-server-hostkey` (write): adds an SSH server pointing at the controller's own host, reads its host key, refuses a wrong fingerprint, trusts the right one, scans again and deletes it. It signs in to nothing. Skipped when the controller host does not answer SSH on port 22.
- `admin.http-api-self` (write): adds an HTTP API pointing at the controller itself, refuses a wrong certificate fingerprint, pins the right one, runs the test call through it and deletes it; the dummy token must not show in any reply. This is the real-network half of the HTTP APIs work (TLS pinning against a self-signed server), which the e2e rig only fakes.
- `live.background-notes` (live): on every node with a chat model loaded, a short request is answered without repeating the background notes to the person (lab run 229 saw a 0.5B model do that; models under 2B now get no notes). Also listed in lab-live-feature-runs so the full live run includes it.

- The `inspect` stage (`testing/lab_features.py`) now also reads the controller's own log from Download diagnostics (needs the admin password secret) and fails on any "save failed" line, a chat or task the controller could not write to disk. Fifteen such lines went unnoticed on dev.207. The log is the end kept in memory since the controller last started.

Run them alone with the workflow's `rows` set to `lab-checks-december-features` (tiers `read,account,write`, plus `live` for the last one).

Not covered and why: the premium feel layout, the phone fixes and the project side pane are browser behaviour with no cluster dependence, so they stay with their e2e scripts (`phonesweep.py`, `projpane.py` and the rest) on the nightly rig. SSH commands and HTTP API calls from a chat on a real model need a server the model may change, so they stay manual.
