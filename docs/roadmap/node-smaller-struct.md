---
title: The node's loose fields are grouped, and the small servers have one list
status: Built; untested on the real cluster, real Windows and real Macs
size: S
manual: Nothing to see; no behaviour changes. Pausing a node from the web UI and the tray, with and without an end time, survives a restart; the node card shows the storage in use, the limit, and the last clean-up; a node that was cut off says why in its History
---
Stage E, the last of the node's design review of 2026-12-24 (`docs/roadmap/node-design-guards.md`). The `Node` struct
had about a hundred fields side by side, and which of them belong together was only in people's heads.

- **Three small types under the same lock:** `pauseState` (4 fields), `nodeDisk` (8: what the folders take and the
  storage limit) and `linkDown` (4: why there is no connection). Each stands in the file that works with it. `Node.mu`
  stays one lock, and nothing is locked differently.
- **The embedding, speech, reranking and decision servers are listed once** (`smallServers`), not in five places that
  each had to be found when a fifth server came. `TestChildProgramsFollowTheRules` refuses a second list.
- The check on the connection's reader knows `beginBoth`, the ticket for both chat engines.

Untested: the real cluster, real Windows and real Macs.
