---
title: Usage per API token
status: Built (this PR); untested on the real cluster
size: M
release: 1.0
e2e: tokenusage.py
---
Idea 8 of the December 24 look at similar projects. The Usage page has a table **By API token**: answers, tokens in and out, embedding requests and pictures per token and month, and **Everything else** as the last row, so the rows add up to the cluster's totals. `outpost spending` prints the same per token.

- `cmd/outpost/token_usage.go`: every wrapper that accepts a token notes its id on the request (`withToken`), and what the request itself waits for is counted from there. The counts are in `local-usage.json` with the per-day totals; nothing of what was asked is kept.
- A chat or task that an app starts runs on without its request and counts as everything else.
- Admins see all tokens, other people their own. A revoked token keeps its name; deleting its owner's account removes it.

Untested: the real cluster, real pictures and embedding models, Safari and Firefox.
