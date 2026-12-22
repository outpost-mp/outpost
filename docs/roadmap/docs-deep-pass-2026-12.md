---
title: Docs deep pass for new self-hosters
status: Built (this PR); documentation only
size: M
manual: Documentation only; the doc drift tests check links and named files, not whether a sentence is true.
---
Every user-facing page read as a new self-hoster would and checked against the code. `docs/troubleshooting.md` now
opens with a symptom index and has new sections for connecting nodes, ports and firewalls, certificates, updates and
rollback, and the command sandbox. Stale statements fixed: platform status in the README, Settings paths, the old
plain-text pooling fallback and sign-in lockout in `SECURITY.md`, a second contradicting "Phoning home" table in
`docs/operations.md`, and planner web search with OpenRouter.
