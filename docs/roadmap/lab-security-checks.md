---
title: Lab checks for the December security fixes
status: Built (this PR); checks run on the lab cluster, not yet run there
size: S
release: 1.0
checks: security.llama-needs-key, security.open-exec-switch, security.exec-nodes-report
manual: Plain users' sandbox rule, outside-text holds and Windows or macOS confinement need a second account or a real Windows or macOS node; covered by Go tests only
---
Gitea lab checks in `testing/lab_checks/security.py` for the fixes in PRs 403, 406, 407, 411 and 414. `security.llama-needs-key` runs a small Python probe on an exec node with a loaded model and fails if any loopback service answers a chat call without the key (needs `python3` on the node, else it skips). `security.open-exec-switch` flips the per-node "everyone's commands" setting and puts it back. `security.exec-nodes-report` lists nodes with no file sandbox and whether they are admin-only. The first and last are read tier, so they run in the nightly lab run; the switch check needs `OUTPOST_LAB_TIERS=read,write` from Run workflow. Passes on the local rig (fake llama-server enforces the key).
