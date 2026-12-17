---
title: A lab run of the prompt cache check alone
status: Built (this PR)
size: S
release: 1.5
checks: live.kv-cache
---
`rows: lab-live-cache-recheck` with the `live` tier runs only `live.kv-cache` (a few minutes), for rechecking the prompt cache after a change to how a chat's prompt is built. Before, the check could only be run with the full live tier (`lab-live-feature-runs`, about 40 minutes), because the chat cache item (`encrypted-kv-cache-offload`) lists no automated checks. No workflow change. Untested: not run on the cluster with this row yet.
