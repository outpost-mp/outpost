---
title: Lab checks for project chat, pull requests on Gitea, graphics cards and Unload on an offline node
status: Built (this PR); untested on the real cluster and against a real Gitea
size: M
release: 1.6
checks: live.project-chat-conversation, live.gitea-pull-request, live.gitea-second-server
stages: inspect
manual: Unload on an offline node is a break of the lab soak (second cluster only), which is not a stage
---
Mark asked on 2026-12-30 which checks were still missing after that night's faults.
- `live.project-chat-conversation`: several messages in one project chat, judged by Outpost's records. A plan asked for waits for approval and is listed as needing the person; "Don't change the README" neither holds a second task for approval nor changes the file; a finished task with passing tests is not listed as untested.
- `live.gitea-pull-request` and `live.gitea-second-server`: a card refused, accepted and *Always allow* on a real Gitea or Forgejo server, and the card coming back when a second server has not started its usual tests. Throwaway repositories only; skipped without `OUTPOST_LAB_GITEA_TOKEN`.
- The `inspect` stage (nightly) now fails when a node's graphics card is missing or cannot be used, its model runs on the processor, or it has a processor-only llama.cpp build beside a card. Nodes that are off are left out.
- The soak has a new break, `unload-away`: Unload while the node is away for a restart must be refused and the saved model and load settings kept.
