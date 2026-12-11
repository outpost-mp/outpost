---
title: Event triggers for saved tasks
status: Built (this PR); untested on the real cluster
size: M
release: 1.5
e2e: triggers.py
---
Survey 2 item C5, approved by the owner on 2026-12-11 with general hooks and plugins left out. A saved task gets a **Start when** list (at most 5) from a fixed set of events: a task of the owner finishes or fails (optionally in one project), the owner uploads a file to a project's Artifacts (optional name pattern; other members' uploads to a shared project do not count), and for admins a node comes back online, goes offline (the 5-minute offline rule) or a model fails to load. A triggered run is unattended like a schedule (node planner, sandboxed nodes, 4-hour cap) and runs as the owner. Guards: 30-second debounce (events combined into one run), at most 6 event runs an hour per saved task, one at a time, loop guard through the chain history (`Task.Chain`, shared with task chains), Pause and Pause all stop triggers. Code: `cmd/outpost/triggers.go`; events come from `chainNext` (`chains.go`), `sweepOfflineNodes` (`notify.go`), the model-op status handler (`controller_models_nodeops.go`) and the Artifacts upload handler (`project_artifacts.go`). UI in `web/scheduled.js`. Tests: `triggers_test.go`, `testing/e2e/triggers.py` (a real upload starting a run on the rig). Untested on the real cluster: node offline and online events from real nodes, model load failures, and a controller restart during the debounce window (pending events are dropped).
