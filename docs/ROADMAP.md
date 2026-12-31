# Outpost roadmap and feature list

This is the one document for what Outpost does, what was built when, what is proposed and what was dropped. The full behaviour of each feature is on the topic pages listed in [USER-GUIDE.md](USER-GUIDE.md); this page is the plan and the status. It replaces the separate roadmap and ideas lists that used to live outside the repo.

Status (updated 2026-12-05): **Rows 1 to 4 shipped in 0.7.0; rows 5 to 23 shipped together in 0.8.0; every row from 25 on is built (see "Built since 0.8.0"). Only row 24 (authenticated, encrypted pooling) is still a proposal.** The release labels below (0.7, 0.8, 0.9, 1.0, 1.1) are the original 2026-10 grouping, which was folded into 0.8.0. The base version moved to **1.0.0** on 2026-11-28, at the owner's say-so, right before the multi-user work.
Version policy: patch numbers go up automatically on every merge to main; the minor rolls after patch 19 (0.8.19 to 0.9.0); a major bump (1.0.0, 2.0.0) is chosen deliberately. Two-digit parts such as 0.10.0 are allowed. Threads never edit `const Version`.

Rows 1 to 23 were approved by the owner on 2026-10-28 and built. **Nothing from 0.8.0 on has been tested on the real cluster, real Windows or a real Mac**, apart from what the owner reports back; see the build notes below and [known-limits.md](known-limits.md).

> **The numbered table is frozen.** New work is one file per item in [roadmap/](roadmap/README.md) (`docs/roadmap/<name>.md`), so parallel PRs do not conflict. Do not add rows here.

| # | Feature | Release | Size | Decision |
| --- | --- | --- | --- | --- |
| 1 | Windows service and code signing | 0.7 | L | Built in 0.7.0 |
| 2 | Login hardening and API tokens | 0.7 | S | Built in 0.7.0 |
| 3 | Your own TLS certificate | 0.7 | S | Built in 0.7.0 |
| 4 | Backup and restore | 0.7 | M | Built in 0.7.0 |
| 5 | Node benchmarks and smart routing | 0.8 | M | Built in 0.8.0 |
| 6 | Best-of-N on hard subtasks | 0.8 | M | Built in 0.8.0 |
| 7 | Auto-resume after a restart | 0.8 | S | Built in 0.8.0 |
| 8 | File browser with per-round diffs | 0.8 | M | Built in 0.8.0 |
| 9 | Live output while subtasks write | 0.8 | M | Built in 0.8.0 |
| 10 | Notifications (browser, ntfy, webhook) | 0.8 | S | Built in 0.8.0 |
| 11 | Projects, attachments and git export | 0.8 | L | Built in 0.8.0 |
| 12 | Model picker sized to each node | 0.8 | M | Built in 0.8.0 |
| 13 | Node-to-node model transfers, hash-checked | 0.8 | L | Built in 0.8.0 |
| 14 | macOS service and tray | 0.8 | M | Built in 0.8.0 |
| 15 | Toolchains on nodes | 0.8 | M | Built in 0.8.0 |
| 16 | Build outputs and zips | 0.8 | M | Built in 0.8.0 |
| 17 | Working on a large codebase (index, .outpostignore) | 0.8 | L | Built in 0.8.0 |
| 18 | Agent mode for fixing and investigating | 0.8 | L | Built in 0.8.0 |
| 19 | Images and screenshots | 0.8 | M | Built in 0.8.0 |
| 20 | UI mockups and visual checks | 0.8 | M | Built in 0.8.0 |
| 21 | Project instructions (OUTPOST.md) | 0.8 | S | Built in 0.8.0 |
| 22 | Web lookups | 0.8 | S | Built in 0.8.0 |
| 23 | Publish a build to the Updates tab | 0.8 | S | Built in 0.8.0 |
| 24 | Tunnel pooling traffic over authenticated TLS | later | L | Proposed (design note only), not approved |
| 25 | One workspace: chats, projects and tasks | 1.0 | L | Built (#300, #312, #313, #319, #320) |
| 26 | Users and sign-in | 1.0 | L | Built (#311) |
| 27 | Per-person data and route gate | 1.0 | M | Built (#311) |
| 28 | Settings split: Mine and Cluster | 1.0 | S | Built (#311) |
| 29 | Paid cloud models permission | 1.0 | S | Built (#311) |
| 30 | Hands-off model placement, Pick best for all | 1.0 | L | Built (#310, #317) |
| 31 | Artifacts: files and folders your chats can search (Stash merged in) | 1.0 | M | Built (#310 and earlier) |
| 32 | Outpost as a tool for others: MCP server, Anthropic and Ollama APIs, embeddings | 0.20 | L | Built (#217, #218) |
| 33 | Chat that works like Claude's: edit and retry, search, instructions, documents in, live preview, memory, run code, research, project chat reads files | 0.20 | L | Built (#216, #219 to #224) |
| 34 | Chat polish 2: export, side-by-side compare, personas, token stats; disk-use view | 0.20 | M | Built (#276, #279) |
| 35 | Headless saved tasks and the Run saved tasks token scope | 1.0 | S | Built (#308) |
| 36 | Editor setup docs (VS Code, Cursor, Continue, JetBrains) | 1.0 | S | Built (#303) |
| 37 | Command line for tasks and status (`outpost status`, `outpost task run --wait`) | later | S | Built (this PR); untested on Windows, macOS terminals, a real CI runner and the real cluster |
| 38 | The 2026-11-05 ideas list (field kit, pause and storage limits, task control, model serving, chat mode and the `/v1` API, labels, working hours, Wake-on-LAN, saved and scheduled tasks, palette, Spending page, plan time estimate, node sparklines, task search, best-of-N comparison, and more) | 0.9 to 0.20 | L | Built (#93 to #100, #145 to #147, #212 to #214) |
| 39 | Smaller additions: 3D models and image generation, GPU speed check, per-node storage limit, Apple Silicon GPU figures, Mac nodes stay awake, release check interval, model catalog refreshes | 0.9 to 1.0 | M | Built (see the topic pages) |
| 40 | Tasks run from any chat's Ask or Task switch and show in a pane beside it; a project conversation chosen in the Threads list also opens in that pane (`/pane/<chat>`, Esc and ‹ Threads go back), and Research in a plain chat runs in the same right pane (`#/chat/<chat>/research`); the Inbox page is gone; the pane cutoff is 900 px | 1.0 | M | Built (#319, #320, #324 conversation in pane, Inbox removal and research in pane 2026-11-30); part of row 25 |
| 41 | Claude Code style task features (compared with Claude Code, approved 2026-11-30): instruction file fallback, search_docs for agent runs, Draft instructions from the files, rewind to request N, per-project format/lint command, CI watch after a PR. Effort levels dropped | 1.0 | M | Built (#340 to #342 and the CI watch PR); untested on real GitHub |
| 42 | Built-in node: the controller can run a node on its own machine (Settings → Nodes, off by default), so one computer can load a model and run tasks with no other machine | 1.0 | M | Built (this PR); untested on Windows, macOS and the real cluster |
| 43 | Project threads like Claude projects: the project chat stays in the middle and its model sends work that needs its own back-and-forth to a thread (`[start thread]`), which opens in the right pane; ＋ New thread by hand (asked for 2026-11-30); changes row 40's conversation pane | 1.0 | M | Built (this PR); untested with real local models and on the cluster |
| 44 | Reactions on answers: a right-click menu on every chat and project answer with 👍 ❤️ 🎉 👎 😕 (a bad one can say what went wrong); the chat's next answers are told about them, and a 👎 note offers a Remember / Add to instructions suggestion (instructions first in a project, memory first in a plain chat). Stored on the controller only; asked for 2026-11-30 | 1.0 | S | Built (this PR); untested with real local models; nothing yet feeds task planning or other chats |
| 45 | Answers that feel like the big chat apps: a real system prompt (answer first, say when unsure, today's date), the model maker's recommended sampler settings per model family, and a short model-written title after a chat's first answer. Part of the 2026-12-02 "frontier feel" list (rows 45 to 49) | 1.0 | S | Built (this PR); untested with real local models and on the cluster |
| 46 | Speed by default: a same-family draft model already on the node is used for speculative decoding, and an 8-bit KV cache is tried before moving the cache to RAM or cutting the context; both fall back to the plain load if llama-server will not start. Draft-free speculation (ngram, MTP) was added later: see `docs/roadmap/spec-decoding-bench.md`. Part of the 2026-12-02 "frontier feel" list | 1.0 | S | Built (this PR); untested on real nodes: no measured speed-up, retry path tested only by unit tests |
| 47 | Long chats keep their start: the part of a chat that no longer fits the model's context is summarized once by the answering node (refreshed about every four turns, on the same grid as the cut so the prompt cache survives) and put in the system message, instead of being dropped silently. Part of the 2026-12-02 "frontier feel" list | 1.0 | M | Built (this PR); untested with real local models: summary quality and the extra wait on slow nodes are unmeasured |
| 48 | Warm up on typing: starting a message wakes a node whose model was unloaded for idleness (`POST /api/chats/warm`, node message `model.wake`), and a message sent before the model is back says "Loading the model on <node>". Part of the 2026-12-02 "frontier feel" list | 1.0 | S | Built (this PR); untested on real nodes: load times, and older nodes ignore the new message |
| 49 | Big models by hardware class: a mixture-of-experts model too big for the GPU loads with just enough layers' experts in RAM (`--n-cpu-moe`, automatic, retried without it if llama-server will not start), the recommended ranking estimates that speed (so big-RAM machines are offered big MoE models, CPU-only machines low-active-parameter ones), and the fit estimate gains a 3% margin. DeepSeek V4.1 Flash was first left out of the catalog (2026-12-02) and added the same day at the owner's request, see row 50. Part of the "frontier feel" list | 1.0 | M | Built (this PR); untested on real GPUs and nodes: speeds are estimates, no measured before/after |
| 50 | DeepSeek V4.1 Flash (1017 weights) in the model catalog at the owner's request (2026-12-02), as three Unsloth quants (UD-IQ1_S, UD-Q2_K_XL, UD-IQ3_XXS): sized by what stays in memory (`resident_bytes`, the rest is read from disk), marked *Special build* (`needs_build`: may need llama.cpp PR #30817 and `--load-mode mmap --lazy-mode on`), never suggested or placed automatically. Replaces the "not added" note under row 49 | 1.0 | S | Built (this PR); untested: whether the shipped llama.cpp loads it, any real machine, the download |
| 51 | Model catalog update at the owner's request (2026-12-02): Qwen3-Embedding-8B added; NVIDIA Nemotron 3.5 Super VL 120B-A12B added as two Unsloth quants (UD-Q3_K_XL, UD-Q4_K_XL, with its vision projector), marked *Special build* and never suggested; the Qwen2.5-Coder 3B, 7B and 14B entries are hidden from suggestions, best-fit ranking and hands-off placement (new `hidden` catalog flag; they stay in the catalog, can be loaded by hand, and downloaded copies keep working). **Not added after checking:** Flint (its llama.cpp pull request #30928 was still open when read, so no stock build runs it) and Qwen3.8-Flash-Next (its engram tables need pull request #31185, also open, and its multi-token-prediction mode a custom branch). Rows 45 to 50 are unchanged; row 50's "never suggested" note now also holds for Nemotron | 1.0 | S | Built (this PR); untested: any download, whether the shipped llama.cpp loads Nemotron 3.5 Super VL, any real machine. Side effect on 4 GB nodes fixed by row 52 |
| 52 | Per-person defaults (multi-user): each person sets their own default planner, instructions for new chats and instructions for every task in Settings → Mine → Defaults (`POST /api/me/prefs`, stored on the user record in `users.json`); empty uses the cluster value. Tasks, saved tasks and schedules use their owner's defaults; the paid-model permission still applies | 1.0 | S | Built (this PR); untested on a real multi-user cluster |
| 53 | Project sharing (multi-user): the owner shares a project (Share… in the project menu) as Can use or Can edit; files, instructions and searchable files are shared, each person's conversations and tasks stay their own (`projectshare.go`, `Project.Members`, `MemberChats`); route gate by role (`projectRouteNeeds`, a test fails for a new project route without an entry); other people's tasks never push with the owner's git token | 1.0 | L | Built (this PR); untested on a real multi-user cluster, Firefox and Safari |
| 52 | Low-memory nodes: a 2 GB machine is offered something in every category: Qwen3.5 0.8B (chat, Vision) and Qwen2.5-Coder 0.5B (code) join the catalog with a 4096 context, and the fit estimate's fixed 600 MB overhead now shrinks for models under 1.6 GB (`overheadFor`). Qwen3.5 2B is flagged as a coding model so a 4 GB node has a suggestion again after the Qwen2.5-Coder hiding in row 51 | 1.0 | S | Built (this PR); untested on a real 2 GB machine: real memory use, speed and answer quality of these tiny models, and whether the default context holds |
| 53 | Special-build models, owner's pick 2026-12-02 ("version check only"): checking showed Outpost already installs the newest official llama.cpp release on a node before every load (`loadPipeline` calls `installRuntimeOn` with no pinned build), so no new version gate was needed. Added: a failed load of a *Special build* model names what it needs and the llama.cpp build the node runs. **Not built:** a minimum-build field (no build numbers are known until the llama.cpp pull requests merge) and CI builds of unmerged pull requests (option 1, declined) | 1.0 | S | Built (this PR); untested on a real node |
| 54 | llama.cpp source settings, owner's ask 2026-12-02: Settings → Updates can hold every node to one llama.cpp build (a tag such as b6789) and name the GitHub repository builds come from; empty (the default) keeps today's newest release from ggml-org/llama.cpp. A build that fails on a node is not fetched again for that node for an hour, and a model that will not load on a build installed just for it sends the node back to its previous build | 1.0 | M | Built (this PR); untested on a real node |
| 55 | Ideas borrowed from Turnstone (reviewed 2026-12-04, owner approved three): **55a** Check cluster notes a node whose llama.cpp build differs from the pinned build (or from the build most nodes run); **55b** risk flags on agent commands; **55c** a per-project Agent commands setting (run all and flag risky, ask before risky, ask before every). `outpost doctor` and Check cluster already existed. Skipped: Slack/Discord gateway, SSO/Postgres, prompt optimizer, Python SDK, hash routing. | 1.0 | S | 55a built (#372); 55b built (#374: warning in the task log, nothing blocked); 55c built (this PR, per the owner's "build" on the mockup in build-shots/agent-command-policy; all three options kept); untested on a real cluster |
| 56 | Streamed tool calls on `/v1` (plan C11, approved 2026-12-04): a streaming `/v1/chat/completions` request with tools now forwards each tool-call fragment as llama-server produces it (new `StreamTools` spec flag, node `job.output` stream `tools`, `tool` live events), instead of one chunk at the end; an older node still works through the end-of-stream fallback | 1.0 | S | Built (this PR); untested: real editors (Continue, Cursor) and a real model's tool-call stream |
| 57 | Pooling over authenticated TLS (row 24, approved 2026-12-04): a helper's RPC server stays on loopback and is reached through the peer server (port 8444, ALPN `outpost-rpc/1`) over a pinned certificate with a per-helper pool token; the main node runs loopback forwarders for `--rpc` (`transfer/stream.go`, `node_rpc.go`, `node_rpc_forward.go`, `ModelLoad.RPCPeers`). Pools with an older node fall back to the plain gatekeeper port | 1.0 | L | Built (this PR); **untested on the real cluster**: speed cost of the TLS hop (measure with the controller-side pooled token rate before and after), Windows and macOS, a helper restart mid-pool |
| 58 | Stats history past an hour (plan C5, approved 2026-12-04): a second ring of 5-minute averages, 2,016 per node (seven days), saved to `nodehist.json` every 10 minutes and on shutdown; `GET /api/node-history?range=1h\|24h\|7d`. The 1h/24h/7d buttons in the node details (`web/nodes.js`) switch the range | 1.0 | M | Built (#379 server side, this PR the switch); untested on the real cluster and in Firefox |
| 59 | Task chains (plan C7, approved 2026-12-04): a saved task names another saved task of the same person to run when one of its runs ends (`then`, `then_when` passed or always); loop guard at save time and at run time, at most 10 steps, stops when schedules are paused or an agent command was skipped (`Task.Declined`); `chains.go`. The *Then run* selects are in the saved-task edit dialog (`web/scheduled.js`) | 1.0 | M | Built (#380 server side, this PR the dialog); untested on the real cluster |
| 60 | Archive chats (plan C12, approved 2026-12-04): **Archive** and **Unarchive** in a chat's menu, **Filter → Archived chats** shows them, **Archive chats older than…** (a button, never automatic); a new message brings a chat back; conversations in a project cannot be archived (`Chat.Archived`, `handleArchiveOlder` in `groups.go`, `web/groups.js`) | 1.0 | S | Built (this PR); untested on the real cluster, Firefox and Safari, phone width |
| 61 | Load a model from chat (plan C4, approved 2026-12-04): admins get a "Load another model…" button under "Pick a specific model…" that opens the Nodes page load dialog for the selected (or first online) node, and a `/load <model> [on <node>]` command in the composer that starts the load with that node's saved load settings and shows a warm-up toast. `/load` alone opens the dialog. Web only, no server change. Untested on real hardware. | 1.0 | S | Built; untested on the real cluster |
| 62 | Chat slash commands (2026-12-05, owner's ask): typing `/` in the chat box lists commands, `/help` shows a local card (commands, box actions, keys, attachment tips), `/new` starts a chat; one registry in `web/chatcmds.js` (`chatCommand(name, desc, run, {args, admin, when})`) for later commands to plug into | 1.0 | S | Built (this PR); untested in Firefox, Safari and on real phones |
| 64 | Stateful `/v1/chat/completions` (round 2 item 21, owner approved 2026-12-05): send `previous_response_id` (the earlier answer's `id`) and only the new messages; the controller puts the saved conversation in front (a system message in the request replaces the saved one). Answers also carry a `timings` block (prompt, cached and completion tokens, tokens per second). Saved in controller memory only, 24 hours, newest 200, only for the token's own owner, `store: false` opts out; an unknown, expired or someone else's id is a 404 (`openai_state.go`) | 1.0 | S | Built (this PR); untested with a real client or node; a restart forgets all saved conversations (clients resend) |
| 62 | URL documents (plan C14, approved 2026-12-04): **Add from link** in the chat ＋ menu; `POST /api/chats/doc-url` has the controller download a page (as text, named by its title), PDF or office/text file on the web-lookup client (internal addresses and redirects to them refused, 25 MB limit) and returns it as an upload for the normal document reader. YouTube captions left out (best-effort part of the plan, not built). Untested against real sites. | 1.0 | S | Built; untested on real sites |
| 63 | Quoted replies and step lists (plan C2, row 43 leftovers, approved 2026-12-04): **↩ Reply** on any chat message sets `reply_to` on the next one (`ChatMsg.ReplyTo`, kept on edit and regenerate, dropped if the id is not in the chat); the model gets a `> quote`, the bubble shows it. The project feed gains `steps` (plan subtask titles with their states, your own tasks only) and task cards in the project chat show them as a checklist. Flagged-command counts per step wait for Turnstone risk flags. Untested on the real cluster and in a live project run. | 1.0 | S | Built; untested on the real cluster |
| 68 | Free the controller's copy of a model once a node holds it (owner approved 2026-12-05): after a controller-stored model has been pushed to a node and the node reports it, the controller drops its files and the model becomes a Hugging Face download that nodes copy from each other; skipped while another node is still being sent it or has a load for it queued; an install that already has stored models keeps their copies after updating (one-time check, `migrateModelCopies`). Settings → Models → *Model copies on the controller* keeps the copy as well (`keep_model_copies`, `freeControllerCopy`) | 1.0 | S | Built (this PR); untested on the real cluster; the freeing runs after a push, not after a node-to-node copy or a Hugging Face download on a node |
| 67 | YouTube transcripts as documents (round 2, owner approved 2026-12-05): **Add from link** with a YouTube link (watch, youtu.be, shorts, embed) adds the video's captions as a text document, read from the watch page without a key (`chat_docs_youtube.go`); completes the part left out of row 62 | 1.0 | S | Built (this PR); untested against the live YouTube (tested against a stub page), and YouTube can change its page or block the controller's address at any time |
| 65 | Security hardening from the 2026-11 code review (owner approved 2026-12-05): **R2** idle timeout on the controller; **R5** Settings → Sign-in security → *Reverse proxies to trust* (`trusted_proxies`, `trustedproxy.go`): `X-Forwarded-For` is believed only from listed proxies; **R8** expired sessions and old lockout records swept every 5 seconds; **R9** task files written 0600 (the public TLS certificate stays 0644); **R3** llama.cpp and stable-diffusion.cpp archives checked against the digest GitHub publishes, when there is one; **R6** `build.yml` runs the race detector and a nightly `e2e.yml` runs the browser scripts; **R10** direct tests for helpers in `node_sd.go`, `controller_toolchain.go` and the new code (the sd-server start/restart logic and pooling are still only tested through other tests). R1 and R7 were already done; R4 stays covered by keeping unsigned builds with SHA-256 checks | 1.0 | M | Built (this PR); untested behind a real proxy, the nightly e2e job has never run on GitHub, existing files keep their old modes |
| 69 | Security notes for multi-user (owner approved 2026-12-05): `docs/security.md` lists who can reach what, what the user gate rests on, and four findings (token owner not re-checked in `authAPI`, links fetched by any user, no cross-person view, per-address lockout); text only, no code change | 1.0 | S | Built (this PR); a reading of the code, not an outside audit |
| 70 | Commands only run where files are confined, for plain users (Fable review T1-15, owner approved 2026-12-05): a task, chat code run or 3D render started by a non-admin only uses exec nodes that report a Landlock layer (Linux); Windows and macOS nodes have no file sandbox, so they stay admin-only unless an admin ticks **everyone's commands** on that node (`NodeRec.OpenExec`, `open_exec` in node settings). Admin and pre-1.0 tasks are unchanged. Task log says "No node can run commands safely for this account" when that is the cause | 1.0 | S | Built (this PR); Windows and macOS nodes untested |
| 72 | Full feature test (owner's ask 2026-12-05): the Gitea lab workflow has a `features` stage with one check per roadmap row (`testing/features/manifest.json`, `testing/lab_checks/`, `testing/lab_suite.py`); a Go test fails when a roadmap row has no manifest entry. Tiers `read` (nightly, safe), `write` (throwaway `lab-test-` items and one disabled test user, hand-started) and `cluster` (model load round trip, hand-started, snapshot first); optional `OUTPOST_LAB_PASSWORD` for routes that refuse API tokens; per-row report. The nightly smoke check now allows 1024 tokens so a reasoning model's thinking no longer fails it as an empty answer. Rows with no automated check are listed in the report (24 at first); the nightly e2e run now includes `flow.py` and `soak.py` (Fable review job spec J-S3; the doc drift spec J-5 was built separately as `docs_drift_test.go`). | 1.0 | M | Built (this PR); passes on the local rig (read and write tiers, 38 checks), **never run on the real cluster**; the cluster tier (the rig's stub models are never "ready" in the library) and checks needing a loaded model or a sign-in are skipped without their settings |
| 71 | Sandboxed commands cannot reach the node's model servers (Fable review T1-13, owner approved 2026-12-05): llama-server and the embeddings server start with a random per-start `LLAMA_API_KEY` in their environment (not argv) and the node sends it as a Bearer token; nodes that lend memory or run a pooled model take no commands unless their sandbox is strict (task log says so). `/health` stays open | 1.0 | S | Built (this PR); real llama.cpp builds untested (the build must honour `LLAMA_API_KEY`; if not, nothing breaks but the server stays open); stable-diffusion server not keyed |
| 72 | Outside text cannot start work without a click (Fable review T1-8, owner approved 2026-12-05): an answer that used web search, a page read, or a document added from a link is *tainted*. Tasks it asks for with `[start task]` are still created, but `Task.HoldReason` makes the plan wait for approval (the task shows "Waiting for you"), and chat cluster tools (start task, load, unload) show their card even when **Always allow** is on. Typed slash commands are never tainted. Research and thread blocks only read, so they start as before. The MCP connector rule (every connector call asks after outside text) is added to the connector plan, which is not built yet | 1.0 | S | Built (this PR); real local models untested |
| 73 | Screenshot and 3D-render node pickers follow the plain-user sandbox rule (Fable review F-3, follow-up to row 70): task screenshots (`chromiumNodeFor`) and 3D renders (`openscadNodeFor`, and the nodes the 3D page lists) only use nodes a non-admin may run commands on; the message names the cause | 1.0 | S | Built (this PR); Windows and macOS nodes untested |
| 74 | Outside-text rule closed up (Fable review F-4 and T3-4, follow-up to row 72): the mark (`ChatMsg.Outside`) now follows messages a marked answer sends to threads, thread briefs, thread reports and finished research, so a thread's own `[start task]` waits too; files read from a project cloned from a git address count as outside text; a planner that was given pages named in the request holds its own first plan (`plannerWebHold`); tool calls a model writes as text are ignored inside code fences and quotes, capped at 5 per answer, and never run for cluster actions on a marked turn. Not covered by design: documents uploaded from disk, pasted text, pictures. Not built: the J-13 table test over every entry path, F-5 (picture server key) | 1.0 | S | Built (this PR); real local models untested |
| 66 | Cluster tools in chat (2026-12-05, owner's ask): chat models get `cluster_status`, `list_models`, `list_tasks`, `task_status`, `task_files` (run at once, chips) and `start_task`, `load_model`, `unload_model` (ask card first; load and unload admin only; own tasks only); card has **Skip** and **Always allow** (per person, per action, undo in Settings → Defaults); typed `/status`, `/models`, `/tasks`, `/task`, `/files`, `/start`, admin `/unload` run the same tools with no model (`cluster_tools.go`, `chat_commands.go`, `web/chatcmds.js`); setting **Let chats use cluster tools**; plan in `plans/chat-cluster-tools.md` | 1.0 | M | Built (this PR); untested with real local models, on the real cluster, in Firefox and Safari |
| 71 | Review fixes and freeze watchdog (2026-12-05 full code review): backups hold **everything** in the data folder except named caches (chats, groups, templates, pictures and 3D models were missing); a plain user's git project uses only its own token or key, and git hooks never run on the controller; updates and llama.cpp builds come from the repository's current address, never a former one; a crashed llama-server or lending server does not come back after it was told to stop; a disabled account's schedules and chains do not run; every JSON request body has a size cap; and a **freeze watchdog** restarts a controller whose locks are stuck, saving a report for the bug report (`watchdog.go`, `docs/operations.md`). | 1.0 | M | Built (PR #402); untested on real git remotes, a real restore, Windows, macOS and the real cluster |
| 76 | Project chat coordinates its threads (audit 2026-12-05, approved by the owner): a `[to thread]` block sends a follow-up into an existing thread (by id or title; unmatched or ambiguous names are noted on the answer; no duplicate thread), a read-only `read_thread` tool and, for models without tools, the named threads put before the question, thread state `waiting on the owner`, ten threads listed, and answers of threads the project chat briefed come back as one "From Outpost" message (20 s window, shares the 5-step cap); extends row 43 | 1.0 | M | Built (this PR); untested with real local models and on the cluster; the Threads pane has no "waiting" marker for threads yet (needs a mockup) |
| 73 | Docs and install audit (Fable review split, 2026-12-05): drift fixed (the Updates tab is gone, macOS is a LaunchDaemon with a menu bar item, testing/README script table, stale status lines); `docs/install.md` gained a requirements table, the controller one-paste and the missing note that port 8443 is not opened for you; `CONTRIBUTING.md` (code map, rules); `docs_drift_test.go` checks links, named files, env vars, routes and the script table with the other unit tests | 1.0 | S | Built (this PR); Windows and macOS steps were read against the code, not run |
| 78 | Node rolls itself back when a fresh update cannot connect (2026-12-05 full code review, T2-5, owner's go-ahead): a node's update trial ends on its first accepted connection instead of after 90 seconds; a new version that goes 10 minutes without one while the controller answers the whole time goes back to the version before, reports why on the Updates tab, sends an **Update rolled back** notification and holds that version back from automatic installs; an absent controller never causes a rollback (`update_trial.go`, `node.go` `trialWatch`, `Hello.TrialFailed`) | 1.0 | S | Built (this PR); the roll-back restart itself is untested on Windows (launcher), macOS and the real cluster; rollouts still use one first node for all platforms |

Sizes: S is about a session of work, M two or three, L more than three. Each release ends with the build, test and zip routine described in `CLAUDE.md`.

What already exists and is built on, not rebuilt: a password login with 7-day sessions, self-signed TLS that nodes pin by fingerprint, a Resume button for interrupted tasks, a single-file viewer, and controller-stored models that nodes download over the LAN.

---

## 0.7: Hardening

Makes Windows nodes update reliably without fighting Defender, tightens the login, and lets the controller VM be rebuilt without losing anything.

### 1. Windows service and code signing

Windows nodes currently run as a per-user process started from the HKCU Run key, so they only run while the user is signed in. Updates also depend on the process handover fixed in 0.6.1.

- **Service:** `outpost install node` on Windows registers an `Outpost Node` service through the Windows service manager (`golang.org/x/sys/windows/svc`; the module is vendored already, the `svc` package may need adding with `vendor_sync.sh`). It starts at boot, restarts on failure, and an update becomes a service stop, a file swap and a start, with no second process to coordinate. Data moves to `C:\ProgramData\outpost\node`, which is already the install folder.
- **Tray:** the tray stays a per-user app and talks to the service over the existing 127.0.0.1 control server. Pause, Quit (now Stop service) and Change controller work as they do today.
- **Signing:** sign `outpost.exe` at build time with `osslsigncode`, which runs on the Linux build machine. Two options:
  - **Azure Artifact Signing**, about $10 a month (confirm in Azure's pricing calculator). Individual developers are eligible only in the US and Canada. Microsoft says signing does not give instant SmartScreen trust, but reputation builds across releases signed by the same identity.
  - **A self-signed certificate** imported into Trusted Publishers on the owner's own machines. Free, and stops "unknown publisher" prompts, but does not help with Defender's machine-learning detections.
- **Fallback, whatever the signing choice:** the installer adds the Defender exclusion for `C:\ProgramData\outpost` itself, with a printed explanation, instead of telling the user to run the command.

Risk: llama.cpp's Vulkan backend under a Windows service (session 0) must be tested on a Windows machine with a GPU before this ships. If the GPU is not usable there, the service starts llama-server in the user's desktop session through the tray instead.

Sources: [Code signing options for Windows apps](https://learn.microsoft.com/en-us/windows/apps/package-and-deploy/code-signing-options), [Artifact Signing pricing](https://azure.microsoft.com/pricing/details/trusted-signing/).

### 2. Login hardening and API tokens

The web UI already has a password, HttpOnly secure cookies and a 0.5-second delay on a wrong password (`handleLogin` in `controller.go`).

- **Lockout:** after 10 failed logins from one IP in 15 minutes, refuse that IP for 15 minutes, and show the count on the Settings page.
- **API tokens:** named tokens created in Settings, sent as `Authorization: Bearer …`, so scripts and the ntfy or webhook features can call the API without a browser session. Stored hashed, each with a last-used time and a Revoke button. `c.auth` accepts either a session cookie or a token.
- **Sessions list:** active sessions shown in Settings, with Sign out everywhere.

### 3. Your own TLS certificate

The controller generates a self-signed certificate, which browsers warn about. Settings gets an upload for a certificate and key, for example from a home-lab CA or a DNS-01 Let's Encrypt certificate. Nodes keep pinning by fingerprint, so after the swap the controller pushes the new fingerprint to connected nodes before it starts using the new certificate. A node that was offline during the change re-pins after the user confirms it in the Nodes tab.

### 4. Backup and restore

- **Backup:** Settings → Download backup produces one `.tar.gz` of `admin.json`, `settings.json`, `nodes.json`, `sessions.json`, `secret.key`, the TLS files and `tasks/`. Models, runtimes and releases are left out by default because they are large and can be downloaded again; a checkbox includes them.
- **Encryption:** `secret.key` protects the Claude API key, so the archive is encrypted with a passphrase typed at download time.
- **Restore:** `outpost install controller --restore backup.tar.gz` on a fresh VM. Nodes reconnect on their own because the node keys and TLS certificate come back unchanged.
- **Scheduled backups:** optional nightly copies to a folder, for example an NFS mount, keeping the last 7.

---

### 0.7.0 build notes (what shipped and what did not)

- **Row 1:** shipped the `OutpostNode` service (launcher plus job object), the admin-shell installer with automatic Defender exclusion, per-user fallback, `uninstall node`, and an optional signing step (`winres/sign.sh`, `winres/selfsign.sh`). The default is **unsigned**: no certificate is configured, so the build is unchanged until you set `OUTPOST_SIGN_PFX` (osslsigncode) or `OUTPOST_SIGN_CMD`. The Azure Artifact Signing versus self-signed decision is still open. Untested: the service on real Windows, Vulkan under session 0, signing, Defender.
- **Row 2:** shipped as written (lockout count on Settings, sessions list, Sign out everywhere, hashed bearer tokens).
- **Row 3:** shipped. Offline nodes are re-pinned with `outpost repin --fingerprint …` on the node, not with a button in the Nodes tab (a node that cannot connect cannot be re-pinned from the controller). Nodes on 0.6.1 ignore the push, so update them first.
- **Row 4:** shipped, including nightly copies. Restore is `install controller --restore FILE`.

### 0.8.0 build notes (rows 5 to 23: what shipped, what did not)

All of this is **untested on the real cluster, on real Windows and on a real Mac**. It was tested with Go unit tests and the e2e rig (stub Claude and OpenRouter servers, fake llama-server, fake Chromium). Where a row is not listed, it shipped as written.

- **Row 5:** shipped. Benchmark speeds and routing only seen against stubs.
- **Row 6:** shipped. The setting defaults to **Hard subtasks**, as planned. Extra copies only run on nodes nothing is waiting for.
- **Row 13:** shipped hash-checked node-to-node transfers (port 8444, up to 3 peers, 64 MiB chunks). **Left out at first, added later:** the Release button (*Release to a node*, PR #65) and the hash re-check before first load (PR #64). Freeing the controller's copy automatically was added as row 68. Controller storage can still be kept as an optional seed (Settings → Models → Model copies on the controller).
- **Row 14:** shipped the per-user LaunchAgent (since replaced by a root LaunchDaemon, because macOS blocks login items from the local network: see install.md; only the tray item still runs as a LaunchAgent). The menu bar item was added later without cgo (PR #67: `tray_darwin.js` run through `osascript`, AppKit through JavaScript for Automation); it has never run on a real Mac.
- **Row 15:** shipped the tool inventory, routing by tool, the Go installer and PowerShell on Windows exec nodes. **Chromium is detected, not installed.**
- **Row 16:** shipped. **Failed builds do not trigger fix rounds**, and files over 1 MiB need the controller to reach the node on port 8444.
- **Row 17:** shipped. The file summary in the index is the **first comment line**, not written by a node.
- **Row 18:** shipped. Agent fix rounds cost more per round than the old single request (the conversation is re-sent every step).
- **Row 19:** shipped. The **mmproj file names and sizes in the catalog are assumptions** and need checking on first download.
- **Row 22:** shipped. The **Claude web search tool name and its price are unverified** against the live API.
- **Rows 7 to 12, 20, 21, 23:** shipped as written. Row 21 is a single Settings box (plus an `OUTPOST.md` in the task's files) until per-project instructions are added.

## 0.8: Smarter cluster

Sends each subtask to the node best suited to it and puts idle nodes to work on quality. Today the dispatcher (`executeTask` in `tasks.go`, around the `workerNodes()` loop) gives each ready subtask to the first free node in ID order, whatever its model or speed.

### 5. Node benchmarks and smart routing

- **Measure:** when a model finishes loading, the node runs a fixed benchmark (a 1,000-token prompt and 256 generated tokens) and reports prompt and generation speed. Real subtasks already record tokens per second (`SubtaskState.TokPerSec`), and a rolling average of those replaces the benchmark figure over time. Figures appear on the Nodes tab.
- **Model strength:** each model gets a tier, Small, Medium or Large, guessed from its parameter count and editable on the Models tab.
- **Difficulty:** the planner tags every subtask `easy`, `normal` or `hard` in the plan JSON, and the plan card shows the tag so it can be changed before approving.
- **Routing:** hard subtasks go to the strongest free model and wait up to 2 minutes for one before taking any free node. Easy subtasks go to the fastest free node, which keeps small nodes busy instead of idle. Normal subtasks take the best score from tier and speed.
- **Reviews:** a review goes to a node at least as strong as the writer when one is free, instead of any other node.

### 6. Best-of-N on hard subtasks

When a hard subtask starts and 2 or more extra nodes are idle, it also runs on up to 2 of them. Candidates that fail a quick syntax check (`python -m py_compile`, `go vet`, `node --check` and so on, on an exec node) are dropped. A judge node then compares the rest against the instructions and picks one, and the log says which node won and why.

It never delays other work: extra copies only start on nodes no ready subtask is waiting for, and they are cancelled if a subtask needs the node. A setting picks Off, Hard subtasks (default) or All subtasks. It runs only on local nodes, so it adds no Claude cost.

### 7. Auto-resume after a restart

Resume already continues an interrupted task from the subtasks that finished (`handleResumeTask`). Today the user presses it after every controller restart or update. In 0.8, tasks interrupted mid-run resume on their own once at least one node with a loaded model reconnects, waiting up to 10 minutes.

Tasks that were planning with Claude are the exception: they stay interrupted, so a restart never spends money without the user. A setting turns auto-resume off. A subtask whose node drops mid-write is already requeued, and that stays as it is.

---

## 0.9: Workflow

Makes a task something you can leave running and come back to: see the files and what changed, watch work as it happens, get pinged when needed, and keep a project across tasks.

### 8. File browser with per-round diffs

- **Files panel:** a file tree beside the thread replaces today's single-file viewer (`/api/tasks/{id}/file`), with syntax highlighting, line numbers and a download button per file.
- **Changes:** before each round writes anything, the controller keeps a copy of the files that round touches in `tasks/<id>/rounds/<n>/`. Each result card gets a Changes button that opens a side-by-side or unified diff of that round, computed in the browser with a small built-in diff (no new dependency).
- **Undo a round:** a button restores the files from that round's copy, recorded in the thread as an event.

### 9. Live output while subtasks write

The node asks llama-server for a streamed response (it already streams internally, see `chat` in `node_llama.go`) and forwards text over the existing WebSocket roughly every 250 ms. The controller keeps the last 64 KB per running subtask in memory only, and the browser receives it through a new server-sent events stream (`/api/tasks/{id}/events`), which also replaces polling for status changes. A running subtask in the thread expands to show its text appearing, with live tokens per second. Planning with Claude streams the same way.

### 10. Notifications

- **Events:** the planner asked a question, a plan is ready to approve, a task finished or failed, the spending cap paused a task, or a node has been offline for 5 minutes. Each can be switched on or off.
- **Channels:** browser notifications while a tab is open; ntfy (set a topic URL, works with a self-hosted ntfy server); a webhook (JSON POST to any URL, for Home Assistant, Discord, or anything else that accepts one).
- **Links:** every notification links straight to the task.

### 11. Projects, attachments and git export

- **Projects:** a project keeps its files plus defaults (planner, review on or off, test command). Every task in it starts from the project's current files, the way a follow-up round does today. The sidebar groups tasks under their project. One task runs per project at a time and later ones queue, which avoids two tasks writing the same files. Tasks with no project work as they do now. Needs a migration for existing tasks: they become one-task projects or stay unfiled.
- **Attachments:** the composer takes files or a `.zip` (up to 50 MB). A zip becomes the task's starting files; loose text files go to the planner as context. Images are left out here (see 19).
- **Git:** a project can start from a git URL (cloned on the controller) and push back after each round: one commit per round, with the request as the message, to a branch the user chooses. Credentials (an HTTPS token or deploy key) are encrypted with `secret.key`. It uses the `git` command on the controller VM, which the installer checks for. Opening a GitHub pull request is optional and needs a token with repo access.

---

## 1.0: Models and nodes

Makes choosing and placing models less guesswork, moves models between nodes safely, and brings macOS up to the other platforms.

### 12. Model picker sized to each node

- **Fit badges:** the Hugging Face file list on the Models tab (`handleHFFiles`) already shows the GGUF files in a repo. Each file gains a badge per node: fits in VRAM, fits split across VRAM and RAM (slower), or does not fit. The estimate covers the weights plus the KV cache at the chosen context size.
- **Suggestions:** a short built-in list of good coding models, refreshed each release, ranked by what fits the largest node.
- **Load where it fits:** after download, one button loads the model on every node it fits fully in VRAM.

### 13. Node-to-node model transfers, checked against controller hashes

Models move between nodes over the LAN instead of from the controller. The controller keeps only each file's SHA-256 hash and the list of which nodes hold it. Nodes check every transfer against that hash, so a tampered or corrupted file is never loaded. (Today a model is either stored on the controller and copied from there, `storage: "controller"`, or downloaded from Hugging Face by every node, `storage: "direct"`; see `controller_models.go`.)

**Where the hash comes from.** The controller records the hash before any node downloads anything, so no node can vouch for its own copy:

- **Hugging Face models:** the controller reads the SHA-256 from the Hugging Face API (the LFS object ID, already read at `controller_models.go` ~line 811) over verified HTTPS when the model is added.
- **Uploaded GGUF files:** the controller hashes the file as it arrives, sends it to one node, then deletes its own copy.
- **Existing controller-stored models:** these keep their hashes and become seeds. A Release storage button sends a model to one node and frees the controller's disk.

**How a transfer works:**

1. A node needs a model, so the controller picks up to 3 peers that hold it and are online, preferring idle ones. It sends the node the peer addresses, each peer's TLS certificate fingerprint, a one-time transfer token, and the expected SHA-256.
2. All of this goes over the node's existing WebSocket to the controller, which is already pinned to the controller's certificate. Someone on the network cannot swap the hash or the peer list.
3. Each peer serves files on a new port (default 8444) with its own self-signed certificate. The downloading node pins that peer's fingerprint, so it cannot be pointed at an impostor, and the peer refuses requests without a valid token.
4. The file is fetched in 64 MiB chunks, split across the peers, and resumes after a dropped connection. The first node to verify a file also publishes a list of chunk hashes, so a bad chunk is caught and fetched again from another peer instead of failing the whole file at the end.
5. Once the whole file is downloaded, the node checks the full SHA-256 against the controller's value. Only a match is moved into the model folder and reported as held. A mismatch is deleted, logged with the peer's name, and that peer is skipped for 1 hour.
6. If no peer has the model, the first node downloads it from Hugging Face, checks the same hash, and becomes the seed.

Nodes also re-check a model's hash in the background before first load after an update, which catches disk corruption. The peer port goes into the installer's firewall rules on Linux and Windows.

Decided: controller storage stays as an optional seed (see the 0.8.0 build notes for what was left out).

### 14. macOS service and tray

macOS nodes already run and use the llama.cpp macOS builds, but only from a terminal.

- **Service (as first planned; since changed to a root LaunchDaemon, see install.md):** `outpost install node` wrote a per-user LaunchAgent. It was meant to be per-user, not a system daemon, so llama.cpp can use the GPU through Metal. Pure Go, so it builds on the current machine.
- **Tray:** built without cgo in PR #67: a JavaScript for Automation script run by `/usr/bin/osascript` draws the menu bar item, so the binary still cross-compiles from Linux. Never run on a real Mac.

---

## 1.1: Building Outpost in Outpost

Closes the gaps so Outpost can be iterated on from its own task page: build all five binaries, look at the UI, and publish the result to the Updates tab. Depends on Projects (11) and on the chunked transfer code from model transfers (13).

### Gap check: what works today for working on Outpost itself

| Cowork ability | Outpost today (v0.6.1) | What is missing |
| --- | --- | --- |
| Compile Go, run commands | Partly. The plan's setup and test commands run with `sh -c` on an exec-enabled Linux node, using whatever is installed, with a 10-minute limit (`testTimeout`, `runExecJob`). | The planner does not know which tools a node has. Windows nodes have no `sh`. Commands run only as tests, never as a build step. |
| Return build outputs | No. Files over 1 MiB cannot travel to or from an exec node (`inlineMax` in `node.go`, `maxRepoFileSize` in `tasks.go`). | Outpost's own binaries are several MB each, so a compiled build cannot come back. |
| Zip files | Partly. The task's files download as one `.zip`. | No zip of build outputs or of chosen files. |
| Read screenshots and images | No. Tasks take text only, and the local models read text only. | Image input for the planner and for vision-capable local models. |
| UI mockups | Partly. Models can write HTML and CSS. | Nothing renders the page or looks at the result. |
| Work on a large codebase | Not in practice. About 11,700 lines of Go plus 113 KB of web files, roughly 150k tokens. | More than a local model's context. The project snapshot is cut to fit, and `vendor/` (2.3 MB) would compete for the same room. |
| Read, run, look, fix | Partly. A fixed plan, write, test, fix pipeline. | Workers cannot open other files, search or run commands themselves. |
| Ask questions mid-work | Partly. Only the planner asks, before the plan. | A worker or fixer that gets stuck cannot ask the user. |
| Project instructions (like CLAUDE.md) | No. | Standing rules for a project. |
| Web lookups | No. | Reading docs for a library or API. |
| Ship what it built | No. | A way to send a finished build to the Updates tab. |

### 15. Toolchains on nodes

- **Inventory:** each node reports the tools it has in its hello message and refreshes the list hourly: `go`, `python3`, `node`, `gcc`, `git`, `zip`, and a headless Chromium. The Nodes tab shows them.
- **Planning and routing:** the planner prompt lists what is available. Each command is sent to a node that has the tool it names, so `go build` goes to a node with Go.
- **Go installer:** like the llama.cpp runtime install today. The controller downloads the official tarball once, checks its SHA-256, and pushes it to the exec nodes the user picks. Outpost needs Go 1.24 or newer (see `go.mod`).
- **Windows:** exec nodes run commands with PowerShell instead of `sh`, and the planner is told which shell each node uses.

### 16. Build outputs and zips

- **Large files:** files of any size, up to 2 GB per job, move between the controller and exec nodes in hash-checked chunks, using the same code as model transfers.
- **Build step:** the plan gains a `build_command` (for example `./build.sh`) and `artifacts` patterns (for example `dist/*`). Builds run after the tests pass.
- **Results:** artifacts appear on the result card and download one by one, as `artifacts.zip`, or with the source in the task zip. The file browser can also zip a set of files the user ticks.

### 17. Working on a large codebase

- **Index:** instead of pasting the whole project into the prompt, the controller keeps an index with each file's path and size, its functions and types (parsed with Go's own parser for `.go` files, simpler patterns for JS and CSS), and a one-line summary a node writes.
- **Planner:** gets the index plus the files it asks for by name, in a short first exchange. That keeps a Claude-planned round on Outpost to a bounded cost.
- **Workers:** get their own files plus the declarations from files those depend on, not whole other files.
- **`.outpostignore`:** like `.gitignore`. It keeps `vendor/` and `dist/` out of prompts while they stay in the project for builds and tests.

### 18. Agent mode for fixing and investigating

Workers and fixers get tools through llama-server's tool-calling support (started with `--jinja`) and the Claude API's tool use:

- `read_file`, `list_files`, `search`
- `write_file`
- `run`, which executes on an exec node
- `ask_user`, which posts a question in the thread and pauses only that subtask

They can read a failing test, open the file it points at, try a fix and re-run, which is the loop Cowork uses. Each run is limited to 30 tool calls and 20 minutes. Agent mode replaces the single-shot fix rounds, and the planner can schedule an `investigate` subtask when a request needs digging before code is written.

### 19. Images and screenshots

- **Attachments:** the composer takes images such as PNG, JPEG and WebP.
- **Claude planner:** images go to Claude as image input.
- **Local planner:** images go to a node running a vision model. llama-server supports these with a separate projector file (`--mmproj`), which the Models tab downloads alongside the model. The model is then marked Vision.
- **Without a vision model:** if no vision model is loaded and the planner is local, the composer says so instead of dropping the image.

### 20. UI mockups and visual checks

- **Screenshots:** an exec node with headless Chromium renders HTML pages, or starts the app and opens it, at desktop (1280 px) and phone (390 px) widths. The screenshots appear in the thread.
- **Visual review:** after UI subtasks, a vision model or Claude compares the screenshots with the request and can trigger a fix, so it looks at what it built.
- **Mockup tasks:** a mockup task produces 2 or 3 variants side by side to pick from before any real code is written.

### 21. Project instructions

Each project has an `OUTPOST.md` at its root, editable in project settings, that goes into every planner, worker and reviewer prompt. For Outpost it would hold rules such as "vendor all dependencies, no cgo on Windows, build with build.sh, keep the web UI vanilla JS" (the same rules as `CLAUDE.md` in this repo).

### 22. Web lookups

- **Pasted links:** the controller fetches URLs pasted in messages as readable text and gives them to the planner.
- **Claude planner:** can optionally use the Claude API's web search tool, which is charged per search and counted against the task's spending cap. Off by default.

### 23. Publish a build

When a task's artifacts include `outpost-<platform>` binaries, the result card offers Publish to Updates, which uploads them as a release (`handleUploadRelease`). Updating the controller or nodes is still the user's click on the Updates tab, and rollback works as it does now. A task never updates the controller it is running on by itself.

**Expectations:** local models alone will struggle with Outpost-sized changes. The realistic setup is Claude as planner and judge, the largest model on the biggest-RAM node for hard subtasks, and the GPUs for the rest. Agent mode and the index are what make that workable.

---

## Built since 0.8.0 (rows 25 to 54)

Dates are 2026-11 unless noted. Each row's user-facing behaviour is described on the topic pages; the notes here say what the row covers and where it changed an earlier row. **All of it is untested on the real cluster, real Windows and a real Mac** unless the owner has said otherwise; each row was covered by Go tests and the local e2e rig only, and the owner reviewed several UI changes.

### 25. One workspace: chats, projects and tasks (rows 11, 16 and 21 touched)

Chat, Projects and Tasks are two places on screen with one conversation engine underneath. Tasks run from any chat's **Ask | Task** switch and show in a pane beside it; unfiled chat tasks carry `chat_id`; Scheduled lists saved chats (API routes and token scopes unchanged).

- **Projects take in tasks.** Tasks with no project keep an empty `ProjectID` (no migration) and show in the sidebar list. A built-in **Inbox** page existed first; it was removed 2026-11-30 (the server still lists the virtual project, the UI ignores it). A finished unfiled task can become a project.
- **One engine.** A project conversation is a Chat with a `project_id`, answered by the Chat engine with the project's instructions, memory, file tools, `[start task]` blocks and research added. A project can hold several conversations; a chat can be moved into or out of a project; "Make this a task" starts the task in the chat's project.
- **Migration.** Each project's old `chat.json` is copied into a chat once and never edited or deleted, so rolling back to an older binary loses nothing.
- **Layout.** Chats are in the left sidebar; the right Chats panel is gone. One "+ New" menu (chat, project, image, 3D model). The task page looks like Chat. Narrow screens and the `/full` link still use the full task page. `#/tasks/<id>` redirects to `#/projects/<project|inbox>/tasks/<id>`.
- Row 11 now means projects with several conversations and an Inbox; row 21 instructions also reach the project conversation. No row was dropped.

### 26 to 29. Multi-user

- **26 Users and sign-in:** accounts with admin and user roles, one-time invite links, per-person sessions and API tokens, an audit log, last-admin protection (`users.go`, `docs/users.md`).
- **27 Per-person data and route gate:** every owned item (tasks, chats, projects, saved tasks, Artifacts, groups, pictures, 3D models, memory) belongs to one person; another person's item returns 404. Routes are admin-only unless listed (`userdata.go`, `scopeRule` and `scopeGate` fail closed).
- **28 Settings split:** Mine and Cluster settings; users see Nodes and Models read-only.
- **29 Paid cloud models permission:** a user may use paid cloud planners only when an admin allows it.
- Best guesses awaiting the owner's review: admins see only their own items (no everyone's-tasks view yet); a user's saved tasks run as that user; ntfy and webhook fire only for admin-owned events; MCP is admin-only; per-day spending is hidden from users; Artifact uploads are not auto-indexed for search.
- **Built later (row 52):** per-person chat instructions, task instructions and default planner. **Project sharing built as row 53.** The security-audit update for multi-user is [security.md](security.md) (row 69).

### 30. Hands-off model placement and Pick best for all

A placement manager keeps a sensible model loaded on each node by itself (Ready models card, a change log with Undo, an Automatic or Manual Model control per node). **Pick best for all** (Nodes header) proposes the best model for every node at once, one confirm, skipping busy, offline and manual nodes. The 60% variety threshold in `place_all.go` is a guess to tune on the real cluster.

### 31. Artifacts (the Stash merged in)

The Stash and Artifacts pages became one, **Artifacts**; stash resources are "files", and a project's stash button is "Searchable files". Files and folders on the controller can be searched by chats with embeddings and citations; projects have their own artifacts. Nodes never store Artifacts or Resources.

### 32 to 34. Chat features borrowed from Claude Desktop, NVIDIA PAIR and Open WebUI (2026-11-20 and 2026-11-22 gap lists)

- **32:** the MCP server (`start_task`, `task_status`, `get_files`, `ask_local_model` and more; MCP-started tasks use local planners only by default), the Anthropic Messages and Ollama APIs with CORS, and `/v1/embeddings`.
- **33:** edit and regenerate, chat search, per-chat instructions, project chat that reads files, PDF/DOCX/XLSX input (pure-Go PDF library, vendored), live preview in a sandboxed iframe with bundled Mermaid, memory, run code in chat, research mode with sources.
- **34:** chat export, compare models side by side, personas, token stats, and the disk-use view.

### 35 and 36. Headless saved tasks and editor docs

A saved task can be marked **Headless**: every run is unattended (no questions, the plan approves itself, node planner only, sandboxed exec nodes only, 4 hour limit). The token scope **Run saved tasks** can only start Headless saved tasks and read their status (`POST /api/templates/{id}/run`, `GET /api/templates/{id}/status`). Editor docs replace IDE plugins, which stay dropped.

### 37. Command line

`outpost status`, `outpost task run [--wait]`, `outpost task get` and `outpost task list` using `--controller` and an API token (`OUTPOST_TOKEN`); `--wait` exits 0 when the task's tests pass and 1 otherwise, so a self-hosted CI runner can use it. No new server endpoints. Approved on 2026-11-27, held until sign-in existed, built 2026-12-02 (`cli.go`; also `task get --files`, `--approve`, `--timeout`, certificate pinning with `--fingerprint` or `--trust`; documented in `chat-and-api.md`). Exit codes: 0 done, 1 failed or tests failing, 2 needs a person, 3 connection or token error, 4 timeout.

### 41. Claude Code style task features

- **Instruction file fallback:** a task's files may hold `OUTPOST.md`, `AGENTS.md` or `CLAUDE.md`; the first one with text is used (in that order), inside the same 8,000-character cap. No setting.
- **`search_docs` for agent runs:** fix rounds and investigate subtasks of a task in a project with searchable files get a `search_docs` tool next to `search` and `read_file`. Not offered when the task's planner is in the cloud and the run is the planner's own (the documents stay on the owner's machines, as for planning).
- **Draft from the files:** a button in the project's Instructions dialog asks the project's planner to read the file list and key files (README, manifests, existing instruction file) and write a first set of rules into the box; nothing is saved until the owner presses Save.
- **Rewind to request N:** in the Changes dialog of an earlier request, **Rewind to after this request** (files and thread) or **Rewind files only** (`POST /api/tasks/{id}/rewind`), built on the existing `rounds/<n>/` copies.
- **Format or lint check:** an optional per-project command (`format_command`) put in front of the test command in the same exec job; a non-zero exit fails the run and feeds the fix rounds. One command, no hooks.
- **CI watch:** after a push with *open PR* on, Outpost polls the commit's GitHub checks with the stored token and runs fix attempts on failures (up to 10 per request, see [ci-fix-until-passing](roadmap/ci-fix-until-passing.md)) (`projects_ci.go`); the watch is not resumed after a controller restart. Full hooks stay rejected (2026-11-22); effort levels dropped.

### 42. Built-in node on the controller

- **What it is:** an optional node run by the controller itself (`controller_localnode.go`). It is this binary started as `outpost node --local`, with its own data folder `local-node/` under the controller's, and it joins over loopback with a key the controller makes, so there is no join token. It appears on the Nodes page as a normal node tagged *this controller*, so placement, planning, chat and tasks use it unchanged.
- **Switch:** Settings → Nodes → *Run models on this controller* (`local_node`), off by default; the New task checklist offers *Use this controller* when no node exists. Removing the node on the Nodes page turns it off.
- **Lifetime:** the controller keeps the child's stdin open and the child quits when it closes, so a controller stop, crash or restart never leaves a stray node. The controller restarts the child if it exits (back-off up to a minute).
- **Not offered:** updates and rollback (it runs the controller's binary), launcher or peer-firewall changes. It reports its RAM minus 2 GB (never below half) so fit checks leave room for the controller.
- **Untested:** Windows and macOS (child process, keep-awake, GPU detection), memory pressure with a model on a small controller VM, and the real cluster.

### 43. Project threads (row 40 changed)

- **What it is:** the project page works like a Claude project. The conversation in the middle is the **project chat** (`ConvChatID`; a new project's first conversation becomes it). Its model answers quick questions there and starts a **thread** for work that needs its own back-and-forth by writing a `[start thread]` block (Title, Brief; at most 3 per answer), like `[start task]`. A thread is a project conversation with `parent_id` set; its first message is the brief, and it is answered by the same model choice as the project chat (`project_threads.go`). A thread cannot start threads.
- **Who decides:** the project chat's own model, in the same answer: no extra classifier call, so no added wait and no model switch on a local node. A model that never writes the block simply answers in the project chat, as before; **＋ New thread** starts one by hand.
- **The pane:** a new thread opens in the right pane by itself after the answer that started it (wide screens), and a card under that answer opens it later. The pane shows the thread as the UI itself in a same-origin frame (`?embed=1`), so the project chat and the thread are both live; this needed `frame-ancestors 'self'` and `X-Frame-Options: SAMEORIGIN` instead of `none`/`DENY`. ↗ opens the thread in the middle. Row 40's "the chat view moves into the pane and the middle waits" is replaced by this.
- **Context back:** the project chat sees its newest ten threads (working, waiting on you or answered) and their latest answers with the project's state, after the owner's message. Row 76 adds follow-ups and reading.
- **Existing projects:** the recorded project chat stays; a project with none gets its oldest conversation. Other conversations show as threads. Nothing is moved or deleted.
- **Quiet project chat (follow-up, 2026-11-30, from a Claude projects screenshot):** thread chips with a curved connector and live status icon instead of "Thread · answered"; message actions only on hover (always on touch); relative time under your messages; the thread's first message labelled "Forwarded from project chat" and a step card of the tasks it started. **Not built:** a quoted reply line (needs a reply-to field on messages), a per-step checklist (tasks expose no subtask titles to the feed) and a live activity line with elapsed timer beyond today's working line.
- **Untested:** whether the owner's local models write the block reliably (the fake node and stub Claude do), the real cluster, Firefox and Safari, real phones.

### Ideas not built or not decided

Build plans for every open item below are in [plans/2026-12-roadmap-plans.md](plans/2026-12-roadmap-plans.md) (2026-12-02, refined 2026-12-04 with a ranked recommendation at the top). The approved items (rows 37, 52 and 53) are built, so their plans were removed from that file. The controller-stored model release button (PR #65) and the macOS menu bar item (PR #67) were already built.


- **Read-only share link for a task** (idea 46 of the 2026-11-05 list): an expiring scoped link, default 24 hours, revocable. Low value for one person; not built.
- **MCP client connectors**: built, see `docs/roadmap/mcp-connectors.md`.
- **Approved 2026-12-04** (plans in `plans/2026-12-roadmap-plans.md`, one PR each): streamed tool calls on `/v1` (row 56), archiving chats, long stats history, "load X" in chat, URL documents, pooling over authenticated TLS (row 24), quoted replies and step checklists, task chains.
- **Skipped by the owner 2026-12-04, do not build unless asked again:** priority queues, per-token limits, LAN node discovery, read-only task share links (above), speech in and out, Ollama or LM Studio as an engine.
- Other candidates from the round 2 list (archive chats, a stateful `/v1` API (both now built, rows 60 and 64), per-token limits, URL and YouTube documents (YouTube built, row 67), Escape handling (declined by the owner 2026-12-05, to avoid accidental stops)) were proposed and are not recorded as approved; check before building.

### 54. llama.cpp source settings (rows 13 and 53 touched)
Asked 2026-12-02 after the README question "how do dependencies like llama.cpp get updated". The default is unchanged: the controller asks the repository for its newest release before each load and installs it if newer.
- **Pin (`llama_build`)** holds every node to one tag; a node that cannot run it keeps its older ceiling (glibc case) or the build it has. A pin older than the recent list is fetched by tag. Pooled loads use the pin too.
- **Repository (`llama_repo`)** is a GitHub `owner/name`. Release files must be named like llama.cpp's. Runtime records remember their repository so a build from another repository is never reused for the same tag.
- **Fallback.** The node's own start-up check already refused a build that cannot run and left the node on its old build; now that failure is remembered (an hour per node, variant and build) instead of re-downloading the same build before every load. New: when a model fails to load (`llama-server exited`) on a build installed for that very load, the node goes back to the previous build, repeats the load once, and sends an *Update failed* notification; if the older build fails too, the node returns to the new build and the first error stands. Not covered: pooled loads, and the controller keeps only one archive per variant, so going back downloads the previous build again (it must still be in the recent release list or be found by tag).
- Untested on real nodes; the rollback path has only unit tests for its pieces.

### Dropped (do not revive)

- **SMB or NFS model share** between nodes (node-to-node transfers, row 13, replace it; an NFS folder is still fine as a backup target). *Reopened 2026-12-12 in another form, at the owner's request: the controller reads models from mounted network folders, see [roadmap/network-model-folders.md](roadmap/network-model-folders.md).*
- **Mock or simulated dev cluster** for contributors (the e2e rig with a stub Claude and fake llama-server is the answer).
- **Mesh or Python 3D generation**: 3D is OpenSCAD only.
- **Cron syntax** for schedules (the Scheduled page uses hours, daily, days, weekly, monthly).
- **LaTeX and notebook output** for research.
- **Plugins** (editor plugins, a pipelines or hooks system): they live outside the single binary.
- **Strata inference engine** and **Bonsai models**: evaluated and not adopted.
- Kept as they are: unsigned builds with SHA-256 checks; the integrated GPU is unused when a discrete GPU exists; CPU-only models are capped near 5 tokens per second.

---

## Security follow-ups

### 24. Tunnel pooling (RPC) traffic over authenticated TLS

**Today:** pooling is opt-in (Settings, off by default) and documented as trusted-LAN only. A helper runs llama.cpp's `ggml-rpc-server` on loopback behind a gatekeeper on port 50052 that checks the source IP. There is no authentication and no encryption on that port. This was the response to the security audit finding (Mark, 2026-10-28: document as trusted-LAN-only and off by default; long term, tunnel it).

**Built as row 57 (2026-12-04), option 2 (direct node to node); the proposal as written:** remove the raw RPC port. Carry the RPC byte stream inside a connection that is already authenticated and encrypted, so a helper listens on loopback only and nothing else on the network can reach it.

Two options:

1. **Relay through the controller.** The main node's llama-server connects to a loopback port on the main node (a local forwarder); the forwarder opens a stream over the node's existing TLS WebSocket to the controller, which pipes it to the helper's WebSocket, where the helper's forwarder connects to `ggml-rpc-server` on loopback. Nothing new to configure, uses the pinned certificate and node tokens already there. Every byte takes two hops through the controller.
2. **Direct node-to-node tunnel.** Reuse the model-transfer approach from row 13 (`transfer/`: own self-signed certificate pinned by the peer, one-time token issued by the controller) for a long-lived TLS stream between main and helper, with the forwarders as above. Better latency and no load on the controller, but it needs the transfer port open between nodes (the installer already opens it) and a streaming mode on that server.

**Open questions**

- **Latency:** every generated token makes many small RPC round trips. Does an extra TLS hop (and for option 1 a second hop through the controller) make a pooled model unusably slow compared with the plain LAN socket? Measure on the real cluster first.
- **Throughput:** loading weights pushes gigabytes through the stream; a WebSocket with message framing and a busy controller VM may cap at well below gigabit. Does the main node still send the weights, or should the helper fetch its share over the peer transfer path?
- **Which node relays:** the controller (simple, single point, maybe slow) or the nodes themselves (fast, needs the peer port reachable)? Nodes behind NAT or on different networks only work with the controller relay.
- **Remaining exposure:** a compromised helper or main node still gets full RPC power over the other; the tunnel fixes the network attacker, not a rogue member.
- **llama.cpp changes:** whether upstream adds RPC authentication or TLS makes the forwarders unnecessary.

The gatekeeper stays only as the fallback for pools that include a node on an older version. **Measure the speed cost on the cluster before relying on it** (snapshot node01 and node02 first).

---

## Testing, risks and open questions

Every feature gets Go unit tests and an end-to-end run with the mock Claude and fake llama-server (`testing/`), plus Playwright screenshots for UI work. The Windows and macOS parts are where testing falls short.

| Area | How it is tested without the real hardware | Gap the owner covers |
| --- | --- | --- |
| Windows service, signing, Defender | Cross-compile, `go vet`, signature check with `osslsigncode verify` | Install and update on a Windows machine with a GPU, including GPU use under the service |
| Routing, best-of-N, auto-resume | Fake nodes with set speeds and tiers; kill and restart the controller mid-task | Real speed differences across the four nodes |
| Live output, notifications | Fake llama-server that streams; local ntfy and webhook receivers | Phone pushes from the real ntfy topic |
| Git export | Local bare repo as the remote | Push to the real remote |
| macOS | Build only | A Mac to run it on |
| Memory pooling, opt-in setting | Go tests (default off, setting gates load, pools dissolved on disable, gatekeeper closes); e2e rig | Real multi-node pools with a real ggml-rpc-server; the upgrade path on a real controller that already had a pool |
| Peer model transfers | Three local nodes, including a peer serving a tampered file, one presenting the wrong certificate, and a connection dropped mid-chunk | Real transfer speeds between the machines |
| Outpost in Outpost | A task on a copy of the Outpost repo that builds all five binaries and screenshots the UI, with mock models | A real round with Claude and the big node, to judge quality |

**Main risks**

- **GPU under a Windows service:** if llama.cpp cannot use the GPU from session 0, the fallback (llama-server started by the tray) adds complexity back.
- **Best-of-N cost:** it uses spare capacity but makes hard subtasks wait for the judge. If the gain is not visible in practice, it stays off by default.
- **Projects:** touches the task model most, so it needs a migration for existing tasks.

**Open questions for the owner**

- [ ] Is the release order right, or should 0.9 (workflow) come before 0.8 (smarter cluster)?
- [ ] Should 1.1 move ahead of 0.8 to 1.0 so iterating on Outpost in Outpost can start sooner? It needs Projects (11) and model transfers (13) first.
- [ ] Code signing: Azure Artifact Signing, a self-signed certificate on the owner's own machines, or skip signing and rely on the Defender exclusion?
- [x] macOS menu bar: built without cgo (PR #67); waiting for a run on a real Mac.
- [ ] Which git host would export push to: GitHub, a self-hosted Gitea or Forgejo, or something else?
- [ ] Is ntfy, Home Assistant or Discord already in use, so notifications target what is used?
- [x] Model transfers: controller storage kept as an optional seed.
- [ ] For working on Outpost: which node gets Go and Chromium, the biggest-RAM node or a GPU desktop?

- **No New task page (2026-12-01).** Chat is the home page (`/`), and the New task page is gone: Task mode in Chat has the project choice, Attach, the planner and other options (Change options), Save for later, example tasks and saved tasks. `#/new` and `#/new/<project>` redirect into it. First-run checklist moved into the empty chat (each step can be dismissed). `POST /api/chats/task` and `/api/chats/{id}/task` take the same options and files as `POST /api/tasks`. Rows changed: the layout note under "Built since 0.8.0" (chat-first UI). Untested: Firefox, Safari, real phones, the real cluster.

- **No-node chat fails fast (2026-12-01):** chat, project threads and Research stop at once with a short message when no node is online with a model loaded (busy nodes are still waited for, up to 5 minutes); the project planner card is grey when nothing can answer; Send is blocked up front; the thread list says "Waiting for a node" instead of "Answering". Untested on a real cluster.
