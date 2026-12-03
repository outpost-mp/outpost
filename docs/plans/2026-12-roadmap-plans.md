# Plans for the open roadmap items (2026-12-02)

One file of build plans for every roadmap item that was still open on 2026-12-02. Part A corrects two items the roadmap listed as not built. Part B covers the three **approved** items, which are being built (one PR each). Part C covers the **proposed** items: plans only, nothing gets built until the owner approves it. File names are relative to `cmd/outpost/` unless they start with `web/`, `docs/` or `testing/`.

Every plan follows the standing rules: one binary, no new runtime dependencies, nodes keep no job data, routes stay admin-only unless `userdata.go` lists them, and a UI change gets a one-file mockup before it is built.

---

## A. Already built (roadmap notes were stale)

- **macOS menu bar icon.** Built in PR #67 (2026-11-04) without cgo: `tray_darwin.js` runs through `/usr/bin/osascript -l JavaScript` (AppKit through the JavaScript-for-Automation bridge), driven by `tray_ui_darwin.go` and the shared `tray_menu.go`; `install node` also writes the `io.outpost.tray` LaunchAgent. `docs/install.md` already describes it. It has **never run on a real Mac**. The plans PR fixes the stale row 14 notes in `docs/ROADMAP.md` (build notes, section 14, open question).
- **Release button for controller-stored models.** Built in PR #65: *Release to a node* on the Models page (`web/models.js`, `handleReleaseModel` and `pickReleaseNode` in `controller_models_store.go`) copies the model to the online node with the most free disk, then frees the controller's copy. The plans PR fixes the row 13 build note and the "Ideas not built" line.

Nothing else to build for either.

---

## B. Approved: being built

### B1. Command line: `outpost status` and `outpost task …` (row 37)

**What:** a client mode of the same binary that talks to a controller over HTTPS with an API token. No new server endpoints.

```
outpost status                               # nodes: online, model, tok/s, busy; running tasks
outpost task list [--all]                    # my tasks: id, status, tests, title (newest 20 unless --all)
outpost task get ID [--files DIR]            # status, plan, test result; --files unzips the task's files
outpost task run "PROMPT" [--project P] [--planner node:ID|auto] [--attach FILE]... [--wait] [--approve] [--timeout 2h]
```

Connection: `--controller https://host:8443` or `OUTPOST_CONTROLLER`; token: `OUTPOST_TOKEN` only (never a flag, so it stays out of shell history and `ps`). TLS: the controller's certificate is self-signed, so the CLI pins it by SHA-256 fingerprint: `--fingerprint` or `OUTPOST_FINGERPRINT` (shown on the controller's Settings page and in `/api/state` for admins). Without one, the first run prints the fingerprint it saw and exits 3, unless `--trust` is given, which saves it to `~/.config/outpost/known_controllers` (trust on first use). A certificate the system trusts (row 3: own certificate) needs no fingerprint.

`--wait` polls `GET /api/tasks/{id}` every 5 s and prints status changes. Exit codes: `0` done with tests passed or no tests; `1` failed, cancelled, or tests failing; `2` the task stopped for a person: questions (`awaiting_answers`, the questions are printed) or a plan to approve (`awaiting_approval` without `--approve`); `3` connection, TLS or token error; `4` `--timeout` passed (the task keeps running). With `--approve`, the CLI calls `POST /api/tasks/{id}/approve` once when the plan is ready. `--json` on every command prints the raw response instead.

**Files:**
- `cli.go` (new): `runCLI(args []string) int`, flag parsing with `flag.NewFlagSet` per subcommand, an `apiClient` (base URL, token, `http.Client` with the pinned transport), and the four commands. Reuse `pinnedTLS` from `main.go` for the fingerprint check (it already pins nodes to the controller).
- `cli_test.go` (new): an `httptest.NewTLSServer` controller stub; tests for fingerprint pin pass/fail, missing token, `run --wait` reaching each exit code, `--approve` calling approve once, `--timeout`, `task get --files` unzipping with path checks (no `..`, no absolute paths).
- `main.go`: `case "status", "task": os.Exit(runCLI(os.Args[1:]))`, and the usage text.
- `docs/chat-and-api.md` (new "Command line" section with a CI example), `docs/ROADMAP.md` row 37 to Built, `testing/README.md` if an e2e script is added (`testing/e2e/cli.py` runs `status` and `task run --wait` against the rig).

**Token and permissions:** a full-access token of a user acts as that user (owner checks in `userdata.go` already apply). `task run` with a `run`-scoped token is refused with a clear message (that scope only starts Headless saved tasks). Paid planners follow the user's Paid permission as in the web UI.

**Untested:** Windows console output, macOS, real CI runners, the real cluster.
**Model:** Sonnet (touches auth and the API).

### B2. Per-person chat instructions and planner defaults (multi-user step 7)

**What:** today *Default instructions for new chats* (`settings.ChatInstructions`), *Instructions for every task* (`settings.Instructions`) and the *Default planner* (`settings.DefaultPlanner`) are one value for the whole cluster, and only admins can see them. Each person gets their own, falling back to the cluster's value when unset, so nothing changes for a one-person cluster.

**Data:** `users.go`, `User` gains `Prefs UserPrefs json:"prefs,omitempty"` with `ChatInstructions`, `TaskInstructions` (`*string`, nil = use the cluster's) and `DefaultPlanner` (`""` = use the cluster's). Saved in `users.json`, so it is in backups already. The single-password setup (no `users.json`) keeps using the cluster values.

**Lookup:** one helper in `userdata.go`: `func (c *Controller) prefsFor(uid string) (chatInstr, taskInstr, planner string)` returning the person's value or the cluster's.

**Callers to switch to `prefsFor`:**
- `chat.go` around line 339 (new chat gets default instructions).
- `chat_versions.go` `handleChatInstructions`: "Use for new chats" saves to the caller's `Prefs.ChatInstructions` instead of the cluster setting (admins included; the cluster default stays editable in Settings → Cluster).
- `tasks_http.go` `createTask`: `set.DefaultPlanner` and `set.Instructions` use the task owner's values (the owner, not the caller, so saved tasks and schedules run with their owner's defaults).
- `projects_chat.go` around line 431 and `templates.go` around line 281: the planner fallback.
- The paid check stays: a person's default planner of `claude` or `openrouter` without the Paid permission falls back to `auto`, as today.

**API:** `GET /api/me` adds `prefs` (with the cluster value as `placeholder` for each); `POST /api/me/prefs` (new, `userAny` in `userdata.go`) takes any of the three fields; an empty string clears to the cluster value. Planner values are checked with `checkPlanner`.

**UI (mockup first):** Settings → **Mine** gets a *Defaults* card: Default planner (same picker as Cluster, with "Cluster default (…)" first), Instructions for new chats, Instructions for every task, each textarea showing the cluster value as placeholder text. Settings → Cluster relabels its three fields "for everyone who has not set their own". Files: `web/settings.js`, `web/style.css` only if needed.

**Tests:** `userprefs_test.go`: fallback to cluster values; user A's prefs never reach user B's chat or task; saved task uses its owner's planner; a non-paid user's `claude` default becomes `auto`; the old single-password setup unchanged. e2e: extend `testing/e2e/groups.py` style with a second user (`testing/e2e/userprefs.py`).

**Untested:** the real cluster. **Model:** Sonnet.

### B3. Project sharing (multi-user step 6) — built as roadmap row 53; as built: members' searchable-files button is hidden (the project stash stays the owner's to manage, everyone's chats search it), and admins can still open any item by id

**What:** a project's owner can share it with other people on the same controller. Like Claude's projects: members share the project's files, instructions, searchable files and settings for planning; **each person's conversations and tasks stay their own** (a member sees their own threads in the project, not the owner's, and the owner does not see the member's). That keeps the per-person rule of row 27 for chats, and avoids one person reading another's private messages by surprise.

**Two roles:**
- **Can use** (default): open the project, chat in it, start tasks (their tasks write to the shared project files, queued behind other tasks by the existing one-task-per-project slot), read and download files, search its searchable files.
- **Can edit**: also change the instructions, the project's defaults and its searchable files, and upload or delete files.
- Owner only: rename, delete, duplicate, share and unshare, git settings and credentials.

**Git:** tasks started by members never push or open PRs with the owner's stored git token (the token is the owner's identity); their rounds are committed locally only, and the card says "Not pushed: only the owner's tasks push". This avoids a member acting as the owner on GitHub.

**Data:** `projects.go`, `Project` gains `Members []ProjectMember json:"members,omitempty"` (`UserID`, `Role` "use" or "edit", `Added`) and `MemberChats map[string]string json:"member_chats,omitempty"` (each member's own project chat, created on first open, like `ConvChatID` for the owner). Older binaries ignore both fields, so rollback only loses the sharing.

**Access check (the security core):** one function in `userdata.go`, `func (c *Controller) projectAccess(uid string, p *Project) string` returning `"owner"`, `"edit"`, `"use"` or `""`. A disabled or deleted user gets `""`.
- `scopeGate`: for owned kind `project`, look up the pattern in a new table `projectRouteNeeds map[string]string` (`"use"`, `"edit"`, `"owner"`); a route not in the table needs `"owner"` (fail closed). Not allowed and not owner: 404 as today. Initial table: `GET /api/projects/{id}`, `/overview`, `/file`, `/download`, `/artifacts` (GET), `/artifacts/file`, `POST /chat`, `/chat/stop` need "use"; `POST /api/projects/{id}` (settings: the handler refuses git fields and the name from non-owners), `POST /file`, artifacts POST and DELETE, `/stash`, `/draft-instructions`, `/suggestions/{sid}/{act}` need "edit"; `DELETE`, `/duplicate`, `/share` need "owner".
- Replace `owns(uid, p.Owner)` / `canUseProject` checks with `projectAccess` in: `canUseProject` (`userdata.go`), `createTask` (`tasks_http.go` line ~180), `chat.go` line ~319, `projects_chat.go` lines ~299 and ~342, `groups.go` ~313, `memory.go` ~234 and ~384, and the project list in `projects.go` ~248 (owned plus shared, with `shared_by` and `role`).
- Project memory: shared with members read-only (it is project knowledge); only editors can approve suggestions.
- The project's stash (`Stash.ProjectID` set): `ownerOfItem("stash")` callers check project access for project stashes (read for "use", change for "edit"); personal stashes unchanged.
- Members' tasks and chats inside the project keep `Owner` = the member; the project list counts only the viewer's own tasks.
- Removing a member or deleting their account: their chats and tasks in the project stay theirs but become read-only for them (the project is no longer reachable, so their chat page says "This project is no longer shared with you"); nothing is deleted.

**API:** `POST /api/projects/{id}/share` (owner only) `{user_id, role}` adds or changes; `DELETE /api/projects/{id}/share/{uid}` removes. `GET /api/users/names` (new, `userAny`): id and display name of enabled users, nothing else, for the share dialog (plain users cannot list accounts today). Each change is written to `audit.log`.

**UI (mockup first):** project menu → **Share…** dialog: list of people with a role select (Can use, Can edit) and Remove, an Add person picker. Project header shows "Shared with 2" for the owner and "Shared by Mark · can use" for a member; the sidebar project list marks shared projects with a small people icon. Edit controls (instructions, upload, delete file) hidden for "use" members. Files: `web/project.js`, `web/dialogs.js`, `web/style.css`.

**Tests:** `projectshare_test.go`: a table test over every `/api/projects/{id}…` route registered in the mux for owner, edit member, use member, stranger and disabled member (fails if a new project route is added without a table entry: the test walks the routes); member's task does not push; member cannot see the owner's project chat or tasks; unshare cuts access at once; project stash and memory access; `GET /api/users/names` leaks no roles or hashes. e2e: `testing/e2e/projectshare.py` with two users.

**Security notes for the PR:** members can make the controller run tasks that execute code on exec nodes, which they already can in their own projects; a "use" member can read everything in the project's files, including any secrets someone put there. The share dialog says so in one line.

**Untested:** the real cluster, Firefox and Safari. **Model:** Sonnet (auth). Build after B2 (both touch `userdata.go` and `users.go`).

---

## C. Proposed, not approved: plans only

Sizes as in the roadmap (S one session, M two or three, L more). Each needs the owner's yes before building.

### C1. Pooling over authenticated TLS (row 24) — L
Row 24 already has the design. Recommended option 2 (direct node-to-node) with option 1 (controller relay) as the fallback for nodes that cannot reach each other.
1. **Measure first** (one session on the real cluster, needs the owner): pooled tokens per second with the plain socket against an `stunnel`-style TLS hop. Stop if the hop costs more than 15%.
2. `transfer/`: add a `stream` mode: `GET /rpc?token=…` upgrades to a raw TLS byte pipe (the peer server already has a pinned certificate and controller-issued one-time tokens).
3. `node_rpc.go`: the helper's `ggml-rpc-server` listens on 127.0.0.1 only; the gatekeeper on 50052 is removed. The main node runs a loopback forwarder per helper (`127.0.0.1:<free port>` → TLS stream to the helper) and llama-server's `--rpc` points at the forwarders.
4. `controller_models_pool.go`: issue a stream token per helper with the pool start, and send the helper's transfer address and fingerprint.
5. Mixed versions: a pool needs all members on the new version; the controller refuses to form one otherwise.
Files: `transfer/stream.go`, `node_rpc.go`, `node_rpc_forward.go`, `controller_models_pool.go`, `docs/cluster.md`. Tests: forwarder byte-exactness, wrong fingerprint refused, token single use. Untested without the cluster: speed.

### C2. Quoted replies and step checklists in project chat (row 43 leftovers) — M, UI
- **Quoted reply:** `ChatMsg` gains `ReplyTo string` (message id); the message menu gets *Reply*; the composer shows a quote bar; the model gets the quoted text as a `> quote` line before the message. Files: `chat.go`, `web/chat.js`, `web/thread.js`.
- **Step checklist:** the thread's step card lists each started task's subtasks with done/running/waiting icons. Needs `projects_chat.go` feed to include `{title, status}` per subtask (from `Task.Subtasks`), and `web/thread.js` to draw it. Live through the existing SSE stream.
Mockup first. Tests: reply survives edit and regenerate; feed includes subtasks only for the viewer's own tasks.

### C3. Read-only task share links (idea 46) — S, UI, touches auth
`shareLink{ID, TaskID, Owner, TokenHash, Expires}` in `share_links.go`, saved in `share_links.json`; `POST /api/tasks/{id}/share` (owner) returns `https://…/s/<token>` (default 24 h, max 7 days); `DELETE` revokes. `GET /s/<token>` serves a minimal read-only page (prompt, plan, status, file tree, file view, zip download) with its own small handler outside `/api/`, no session, constant-time token check, `Cache-Control: no-store`, `Referrer-Policy: no-referrer`. Never shows messages from other people, tokens or node addresses. Tests: expiry, revoke, no access to other tasks or any `/api/` route. Value is low for one person; recommend only if the owner shares results with others.

### C4. "Load X" in chat — S
The chat model picker gains *Load another model…*, which opens the existing Models load dialog for a chosen node, and a slash command `/load <model> [on <node>]` in the composer that calls `POST /api/nodes/{id}/load` (admin only; users see the command greyed). The chat says "Loading <model> on <node>" with the existing warm-up line (row 48). No model-written tool calls (a local model deciding to swap models is unpredictable). Files: `web/chat.js`, `chat.go` (none if purely client side). Mockup first.

### C5. Stats history past an hour — M
`nodehist.go` keeps 120 points (one hour). Add a second, coarser ring per node: 5-minute averages for 7 days (2,016 points, about 40 KB per node), saved to `nodehist.json` every 10 minutes and on shutdown so a restart keeps it. `GET /api/node-history?range=1h|24h|7d`. Node details overlay gets a 1h/24h/7d switch. Files: `nodehist.go`, `web/nodes.js`. No new dependency (sparklines are already drawn in code). Mockup first (small).

### C6. Speech in and out — M, UI
Browser-only first: the composer's microphone button uses the Web Speech API where the browser has it (Chrome, Edge, Safari; Firefox does not), and each answer gets a *Read aloud* button with `speechSynthesis`. No server change, no models. A later step (not in this plan) would run whisper.cpp on a node. Files: `web/chat.js`, `web/style.css`. Untested: Firefox (no recognition there: the button is hidden), phones.

### C7. Task chains — M
A saved task gains `Then string` (another saved task's id) and `ThenWhen` (`passed` or `always`). When a task from that saved task finishes, the next one starts in the same project with the previous task's files (the project's files already carry over). Loop guard: a chain stops after 10 steps or on a repeat. Files: `templates.go`, `tasks_dispatch.go` (hook at task end), `web/` saved-task dialog. Headless chains only run Headless steps.

### C8. Priority queues — S
`Task.Priority` (`high`, `normal`, `low`, default normal). The dispatcher (`tasks_dispatch.go`, `workerNodes` loop) and the project slot (`projects.go execTask`) order waiting work by priority, then age. Scheduled and Headless runs default to low. A small select in the task options. Starvation guard: a low task waiting more than an hour counts as normal.

### C9. LAN node discovery — M
The controller answers mDNS for `_outpost._tcp.local` (pure Go, a small responder: no new dependency, or the vendored `golang.org/x/net` if already present; check before building). `outpost install node` without `--controller` browses for 5 s and, if exactly one controller answers, shows its address and fingerprint and asks to confirm; the join token is still required, so discovery never grants access. Off by default on the controller (Settings → Cluster) because it announces the controller on the network. Untested: Windows and macOS mDNS, VLANs.

### C10. Ollama or LM Studio as an engine — L
A node setting *Engine: llama.cpp (built in) / Ollama / LM Studio* with the local URL. `node_llama.go` gets an `engine` interface (`load`, `unload`, `chat`, `stream`, `health`), with the current llama-server code as one implementation and an OpenAI-compatible client (both expose `/v1/chat/completions`) as the other. Models are then the engine's own (listed from its API), so fit checks, placement, pooling, speculative decoding and the KV-cache retries do not apply to those nodes; the Nodes page labels them. Recommend only if the owner already runs Ollama somewhere; it adds a second path that the reliability rule argues against.

### C11. Streamed tool calls on `/v1` — S
`openai_api.go` (around line 365) sends all tool calls in one chunk at the end. Forward them incrementally: when the node streams `tool_calls` deltas (llama-server does with `--jinja`), pass each delta through with its `index`, `id` and `function.arguments` fragment, as OpenAI clients expect. Needs the node's stream to carry deltas (`node_llama.go chat`). Test with recorded llama-server streams and the `openai` Python client against the rig.

### C12. Archiving chats — S, UI
`Chat.Archived bool`; archived chats leave the sidebar and search unless *Show archived* is on; *Archive* and *Unarchive* in the chat menu; *Archive chats older than N days* in the sidebar's filter menu (no automatic archiving). Files: `chat.go`, `web/chat.js`. Rollback-safe (older binaries ignore the field and show everything).

### C13. Per-token limits — S
`apiToken` gains `DailyUSD float64` and `DailyRequests int` (0 = no limit). Counted in memory per day, saved with the tokens on change; over the limit returns 429 with a clear message. Settings → API tokens shows the two fields under Advanced. Files: `controller_auth.go`, `openai_api.go`, `ollama_api.go`, `spend.go` (cost per token owner), `web/settings.js`.

### C14. URL and YouTube documents — M
- **URL:** *Add from link* in the chat's documents menu uses `fetchPageText` (`weblookup.go`, with its private-IP block) and stores the text as a chat document like an uploaded file (`chat_docs.go`). PDFs at a URL go through the existing PDF reader.
- **YouTube:** the caption track only: read the page's `captionTracks` JSON and fetch the timed-text XML (no video download, no new dependency). No captions → say so. This scraping can break when YouTube changes its page; mark it best-effort.
Files: `chat_docs.go`, `weblookup.go`, `web/chat.js`.

### Skipped
- **MCP client connectors:** skipped by the owner; no plan.
