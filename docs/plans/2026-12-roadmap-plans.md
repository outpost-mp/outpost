# Plans for the open roadmap items (2026-12-02, refined 2026-12-04)

Build plans for every roadmap item still open. Nothing in part C gets built until the owner picks it. File names are relative to `cmd/outpost/` unless they start with `web/`, `docs/` or `testing/`.

Every plan follows the standing rules: one binary, no new runtime dependencies, nodes keep no job data, routes stay admin-only unless `userdata.go` lists them, and a UI change gets a one-file mockup before it is built.

---

## Recommendation (ranked, 2026-12-04)

Ranked by value for a one-person cluster that runs local models, against risk. Sizes: S one session, M two or three, L more.

| Rank | Item | Size | Why this place |
| --- | --- | --- | --- |
| 1 | C11 Streamed tool calls on `/v1` | S | Fixes how editors (row 36: Continue, Cursor) see tool calls today; no UI. Touches the node message protocol, so Sonnet builds it |
| 2 | C12 Archiving chats | S | Small, no risk to other data, rollback-safe; the sidebar grows every day |
| 3 | C5 Stats history past an hour | M | Helps the real-cluster testing that is still open; read-only, no protocol change |
| 4 | C4 "Load X" in chat | S | Saves a trip to the Nodes page; uses routes that exist |
| 5 | C14 URL documents (YouTube optional) | M | Uses the web lookup that exists; YouTube part is best-effort and can be left out |
| 6 | C1 Pooling over authenticated TLS | L | The only security item; needs a cluster measurement first, so it starts with the owner |
| 7 | C8 Priority queues | M | Needs a shared waiting list across task loops (concurrency); little value until several people queue work |
| 8 | C2 Quoted replies and step checklists | M | Nice in project chat; UI work |
| 9 | C7 Task chains | M | Useful with schedules; interacts with the new per-project agent command setting |
| 10 | C13 Per-token limits | S | Only matters when tokens are handed to other people or tools |
| 11 | C9 LAN node discovery | M | Saves one paste per node install; hand-written mDNS, untestable on Windows and macOS from here |
| 12 | C3 Read-only task share links | S | Low value for one person; touches auth |
| Flag | C6 Speech in and out | M | Firefox (the owner's browser) has no speech recognition, so the microphone half would not show for him |
| Flag | C10 Ollama or LM Studio as an engine | L | Recommend dropping: a second engine path that most of Outpost's model features skip, and a runtime dependency Outpost does not install |

Not planned, need the owner to say what was meant: the "stateful `/v1` API" and "Escape handling" lines from the round 2 list. A stateful `/v1` (server-side conversation state) is not recommended: OpenAI-style clients send the whole history anyway.

### Overlap with the Turnstone items (being built in another thread, 2026-12-04)
- **Cluster doctor:** already built (`doctor.go`, `clustercheck.go`, the Check cluster button); that thread adds a llama.cpp build mismatch note. C5 (stats history) and C9 (discovery) could add checks there later; neither depends on it.
- **Risk flags on agent commands** (`agent_risk.go`) and **per-project Agent commands setting** (Run all / Ask before risky / Ask before every): C7 chains and C8 low-priority scheduled runs are unattended, so with "Ask" set their commands are skipped, not waited on. A chain step should stop the chain when a command was skipped, and its card should say so. C2's step checklist should show a flagged-command count per subtask once risk flags exist. C3 share links must not show the risk reasons' command text if it holds secrets (show the reason only).

### Checked against the dropped list and product rules
Nothing below revives a dropped item (SMB/NFS share, mock cluster, Python or mesh 3D, cron syntax, LaTeX, plugins, Strata, Bonsai, per-task reasoning effort levels, builds of unmerged llama.cpp pull requests). C10 is the only plan at odds with the rules (see Flag above).

---

## A. Already built (roadmap notes were stale on 2026-12-02)

- **macOS menu bar icon:** PR #67, `tray_darwin.js` through `osascript -l JavaScript`; never run on a real Mac.
- **Release button for controller-stored models:** PR #65, *Release to a node* on the Models page.

## B. Approved items: all built

- **B1 Command line** (`outpost status`, `outpost task list|get|run --wait`): built in #366 (row 37).
- **B2 Per-person defaults:** built in #368 (row 52).
- **B3 Project sharing:** built in #371 (row 53). As built, members' searchable-files button is hidden and admins can still open any item by id.

The full B plans were removed in the 2026-12-04 refinement; the PRs and `docs/ROADMAP.md` rows hold what was built.

---

## C. Proposed, not approved: plans only

Each plan lists files, steps, tests, risks and the build model (per the project rule: Haiku for small mechanical work, Sonnet for protocol, auth, concurrency or many files).

### C11. Streamed tool calls on `/v1` — S, Sonnet (node protocol)
Today the node already reads llama-server's `tool_calls` deltas (`node_llama.go` around line 828) but only sends the finished list; `openai_api.go` (around line 360) then sends all calls in one chunk at the end.
1. `proto.go`: add an optional `ToolDelta` field to the streamed chat message (`index`, `id`, `name`, `args` fragment). Older controllers ignore it.
2. `node_llama.go`: in the delta loop, emit each fragment through the existing stream callback as well as accumulating it.
3. `openai_api.go`: when deltas arrive, pass each as `{"tool_calls":[{"index","id","type","function":{"name","arguments"}}]}`; send `id` and `name` only on the first fragment of each index. Keep the end-of-stream chunk only for nodes that sent no deltas (older nodes).
4. `docs/chat-and-api.md`: one line.
Tests: recorded llama-server streams (two parallel calls, split arguments) replayed through the node parser; `openai_api_test.go` checks the chunk sequence and that an old-node stream still works. e2e: the `openai` Python client against the rig with a fake-llama stream.
Risk: mixed versions during an update (covered by the fallback); a model that streams malformed arguments now shows them to the client earlier (same as OpenAI).

### C12. Archiving chats — S, Haiku, UI (mockup)
1. `chat.go`: `Chat.Archived bool json:"archived,omitempty"`; `POST /api/chats/{id}/archive` with `{archived: bool}` (owner check as other chat routes; add to `userdata.go` with the `chat` owned kind).
2. `POST /api/chats/archive-older` `{days}`: archives the caller's own chats not updated in N days; returns the count.
3. List and search handlers skip archived chats unless `?archived=1`.
4. `web/chat.js`: *Archive* / *Unarchive* in the chat menu; *Show archived* and *Archive chats older than…* in the sidebar filter menu. No automatic archiving.
5. `docs/using-tasks.md` or the chat page doc: short section.
Tests: owner-only, list filter, older-than count, rollback (older binary ignores the field). Project chats are not archivable (they belong to the project).

### C5. Stats history past an hour — M, Sonnet (persistence, concurrency)
`nodehist.go` keeps 120 points per node (`histPoints`, one hour) in memory; `GET /api/node-history` serves it, `web/nodes.js` polls it.
1. `nodehist.go`: a second ring per node of 5-minute averages, 2,016 points (7 days), filled when each 5-minute bucket closes.
2. Save the coarse rings to `nodehist.json` in the controller data dir every 10 minutes and on shutdown (write to temp, then rename); load at start; drop nodes that no longer exist.
3. `GET /api/node-history?range=1h|24h|7d` (default 1h, unchanged response shape).
4. `web/nodes.js`: a 1h / 24h / 7d switch in the node details overlay only (the list keeps the 1h sparkline). Mockup first (small).
5. `docs/cluster.md`: one line.
Tests: bucket averaging, ring wrap, save and load round-trip, a corrupt file is ignored. Risk: about 40 KB per node on disk, fine past 10 nodes.

### C4. "Load X" in chat — S, Haiku, UI (mockup)
1. `web/chat.js`: the model picker gains *Load another model…*, which opens the Models page's existing load dialog for a chosen node (`GET /api/nodes/{id}/load-options`, `POST /api/nodes/{id}/load`).
2. Composer slash command `/load <model> [on <node>]`, matched against the load options; ambiguous names list the matches. Admin only (the load routes are admin only); other users do not see it.
3. The chat shows "Loading <model> on <node>" with the warm-up line from row 48.
No server change; no model-written tool call (a local model swapping models is unpredictable). Tests: e2e script against the rig (load via slash command, fake llama). `docs/` chat page: one line.

### C14. URL and YouTube documents — M, Sonnet (fetching untrusted content)
1. `chat_docs.go`: *Add from link* `POST /api/chats/{id}/docs/url` `{url}` stores the text as a chat document, like an upload, named by the page title.
2. `weblookup.go`: `fetchPageText` refuses non-text types, so add `fetchURLBytes(ctx, url, maxBytes)` on the same `webClient(false)` (private addresses and redirects to them blocked) for PDFs, which then go through the existing PDF reader. Documents get the upload size limit, not `webMaxText`.
3. **YouTube (optional, best-effort):** read `captionTracks` from the watch page and fetch the timed-text XML; no captions means say so. Breaks when YouTube changes its page; leave it out if the owner does not need it.
4. `web/chat.js`: *Add from link* in the documents menu. `docs/`: chat page section.
Tests: private-address and redirect refusal, PDF path, size limit, caption XML parsing from a saved sample.

### C1. Pooling over authenticated TLS (row 24) — L, Opus plans / Sonnet builds (pooling, security)
Row 24 has the design. Option 2 (direct node to node) with option 1 (controller relay) as the fallback.
1. **Measure first** (one session on the real cluster, needs the owner and a snapshot of node01 and node02): pooled tokens per second with the plain socket against an `stunnel`-style TLS hop. Stop if the hop costs more than 15%.
2. `transfer/stream.go`: `GET /rpc?token=…` upgrades to a raw TLS byte pipe (the peer server already has a pinned certificate and controller-issued single-use tokens).
3. `node_rpc.go`: the helper's `ggml-rpc-server` listens on 127.0.0.1 only; the gatekeeper on 50052 goes. `node_rpc_forward.go` (new): the main node runs a loopback forwarder per helper and llama-server's `--rpc` points at the forwarders.
4. `controller_models_pool.go`: a stream token per helper at pool start, plus the helper's transfer address and fingerprint.
5. A pool needs all members on the new version; the controller refuses to form one otherwise and says why.
6. `docs/cluster.md`, `docs/ROADMAP.md` row 24.
Tests: forwarder byte-exactness, wrong fingerprint refused, token single use, mixed-version refusal. Untested from here: speed, real pooling.

### SKIPPED (owner, 2026-12-04) C8. Priority queues — M (was S), Sonnet (concurrency)
Checked 2026-12-04: there is no shared queue. Each task runs its own dispatch loop (`tasks_dispatch.go`, `workerNodes` in `tasks_calls.go`) and takes free nodes first come; tasks in one project wait on a one-slot channel (`projects.go` `execTask`, `p.slot`), which has no order.
1. `tasks.go`: `Task.Priority` (`high`, `normal`, `low`; empty = normal). Scheduled and Headless runs default to low.
2. A controller-wide `demand` registry: each dispatch loop registers its ready subtasks with the task's priority and age. Before placing on a free node, a loop yields if a higher-priority task has ready work waiting (one check under one lock).
3. `projects.go`: replace the slot channel with an ordered wait list (priority, then age) and a condition variable; keep the one-at-a-time rule and cancellation.
4. Starvation guard: a low task waiting more than an hour counts as normal.
5. A small select in the task options (`web/`); `docs/using-tasks.md`.
Tests: ordering, starvation guard, cancel while waiting, `-race`. Risk: deadlock or lost wake-ups in the new wait list; this is why it is Sonnet and M.

### C2. Quoted replies and step checklists in project chat (row 43 leftovers) — M, Sonnet, UI (mockup)
- **Quoted reply:** `ChatMsg.ReplyTo string` (message id) in `chat.go` (not the wire `Envelope.ReplyTo` in `proto.go`, which is unrelated); *Reply* in the message menu; a quote bar in the composer; the model gets the quoted text as a `> quote` line. Files: `chat.go`, `web/chat.js`, `web/thread.js`.
- **Step checklist:** the thread's step card lists each started task's subtasks with done, running and waiting icons. `projects_chat.go` does not read subtasks today; its feed adds `{title, status}` from `Task.Subtasks` for the viewer's own tasks only (row 53 sharing). `web/thread.js` draws it, live through the existing stream. Later: a flagged-command count per subtask (Turnstone risk flags).
Tests: reply survives edit and regenerate; the feed never includes another member's task.

### C7. Task chains — M, Sonnet
1. `templates.go`: `Template.Then string` (another saved task's id, same owner) and `ThenWhen` (`passed` or `always`).
2. `tasks_dispatch.go`: at task end, if the task came from a saved task with `Then`, start the next one in the same project (files carry over already) with the same owner.
3. Loop guard: stop after 10 steps or on a repeat id. Headless chains only run Headless steps. A step whose agent command was skipped under the project's "Ask" setting stops the chain and says so.
4. Saved-task dialog in `web/`: a *Then run* select. `docs/using-tasks.md`.
Tests: chain of three, `passed` stops on failure, loop guard, owner check (cannot chain to another person's saved task).

### SKIPPED (owner, 2026-12-04) C13. Per-token limits — S, Sonnet (auth)
1. `controller_auth.go`: `apiToken` gains `DailyUSD float64` and `DailyRequests int` (0 = no limit); counters in memory per token per day, reset at local midnight, not persisted (a restart resets them; say so in the docs).
2. Check in the token middleware for `/v1`, Anthropic, Ollama and MCP routes (`openai_api.go`, `ollama_api.go`); cost from `spend.go`. Over the limit: 429 with a plain message.
3. `web/settings.js`: two fields under Advanced in the token dialog. `docs/chat-and-api.md`.
Tests: request limit, cost limit, reset, 429 body.

### SKIPPED (owner, 2026-12-04) C9. LAN node discovery — M, Sonnet
`golang.org/x/net` is **not** vendored (only `x/sys`), so the responder is hand-written: a minimal DNS packer for one PTR, SRV, TXT (fingerprint) and A record over `net.ListenMulticastUDP` on 224.0.0.251:5353.
1. `mdns.go` (new): responder (controller) and a 5-second browser (installer).
2. Controller: off by default; Settings → Cluster toggle, because it announces the controller.
3. `install node` without `--controller`: browse; if exactly one answers, show address and fingerprint and ask to confirm. The join token is still required, so discovery grants nothing. The Add-node one-liner stays as it is.
4. `docs/install.md`.
Tests: packet encode and decode round-trip, browser against an in-process responder. Untested: Windows and macOS multicast, VLANs, Windows firewall prompts.

### SKIPPED (owner, 2026-12-04) C3. Read-only task share links (idea 46) — S, Sonnet (auth), UI
`share_links.go` (new): `shareLink{ID, TaskID, Owner, TokenHash, Expires}` in `share_links.json`; `POST /api/tasks/{id}/share` (owner) returns `https://…/s/<token>` (default 24 h, max 7 days); `DELETE` revokes. `GET /s/<token>` serves a minimal read-only page (prompt, plan, status, file tree, file view, zip) outside `/api/`, no session, constant-time token check, `Cache-Control: no-store`, `Referrer-Policy: no-referrer`. Never shows other people's messages, tokens, node addresses or command text from risk flags. Tests: expiry, revoke, no reach into other tasks or any `/api/` route.

### SKIPPED (owner, 2026-12-04) C6. Speech in and out — M, Haiku, UI (flagged)
Browser only: a microphone button using the Web Speech API where it exists (Chrome, Edge, Safari) and *Read aloud* per answer with `speechSynthesis` (works in Firefox). Firefox has no recognition, so the owner would get only *Read aloud*. Files: `web/chat.js`, `web/style.css`. A later step (not planned) would run whisper.cpp on a node. Suggest building only *Read aloud* (S) if anything.

### SKIPPED (owner, 2026-12-04) C10. Ollama or LM Studio as an engine — L (flagged: recommend drop)
An `engine` interface in `node_llama.go` with an OpenAI-compatible client beside llama-server. Fit checks, placement, pooling, draft models, KV-cache retries, MoE offload and the llama.cpp source settings (rows 46, 49, 54) would not apply to those nodes, and the engine is a runtime dependency Outpost does not install. Against the reliability and self-contained rules; build only if the owner already runs one of them and asks.

### Skipped
- **MCP client connectors:** skipped by the owner; no plan.
