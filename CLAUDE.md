# Outpost

Self-hosted distributed local-AI cluster, written in Go as **one binary** with two modes:
`controller` (web UI, planning, job dispatch, model and release storage) and `node` (runs
llama.cpp, runs commands, keeps no job data except encrypted chat caches, see the rules below). Base version: **1.0.0** (set by hand 2026-11-28, at the owner's say-so, before multi-user work) (`const Version` in `cmd/outpost/proto.go`; releases are stamped higher by CI, see below).

The owner uses it to fan programming tasks out across their home machines, as a supplement to Claude Code.
You describe a task in the web UI; a planner (Claude API, or a local model on a node) splits it into
subtasks, asks questions if unclear, shows a plan to approve; nodes write the files in parallel; the
controller reviews, runs tests on an exec-enabled node, fixes failures, and offers a zip.

Read `README.md` (short overview) and `docs/USER-GUIDE.md` (index of the topic pages `docs/getting-started.md` (step-by-step first cluster), `troubleshooting.md`, `install.md`, `models.md`, `using-tasks.md`, `cluster.md`, `chat-and-api.md`, `operations.md`, `known-limits.md`: full user-facing behaviour) and `docs/ROADMAP.md` (roadmap and feature list: rows 1 to 73, what was built, proposed and dropped) for what was built (rows 1 to 23, all
shipped by 0.8.0) and the notes on what is untested.
`docs/ARCHITECTURE.md` explains the data folders, node connection, task lifecycle and update flow.

## Owner preferences (standing)
- **Version numbering:** patch numbers are automatic (see below); only a **major** bump must be deliberate (owner's words, 2026-10-28: he only cares that major version numbers are deliberate). Minor bumps are by hand in `cmd/outpost/proto.go` but need no special sign-off. Two-digit components (0.8.10, 0.10.0) are fine at the owner's say-so (2026-10-28), so versions are always compared numerically, never as strings. The 0.8.0 pin was a one-time request for that single combined release.
- Keep Outpost **self-contained in the binary** (without making it huge) so updates and rollbacks stay easy.
  Zero runtime dependencies on nodes except what Outpost installs itself (llama.cpp builds, bundled libgomp).
- Hands-off flow: the owner approves a plan, nodes work, the finished output is downloadable from the web UI.
- Linux machines use a single admin login (kept in the private project artifact, not in the repo).
- The Add-node command shown in the UI must be a single paste with no scp line:
  `sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install node --join TOKEN`
- Update the matching topic page under `docs/` (and `README.md` only if the short overview changes) for every user-visible change. **Patch and minor versions are automatic**: every push to `main` is built as the next patch after the latest `v*` tag (0.8.0 -> 0.8.1 -> 0.8.2), and after patch 19 the minor rolls (0.8.19 -> 0.9.0, 0.9.19 -> 0.10.0), stamped at build time by `.github/next-version.sh` and `OUTPOST_VERSION` in `build.sh`, with nothing committed back. A hand-made minor bump needs no sign-off either; only a **major** bump (1.0.0, 2.0.0) must be deliberate, at the owner's say-so. PRs must not bump `Version` for a patch. `const Version` in `cmd/outpost/proto.go` is only the base: to move to a new minor or major, change it by hand, and the next build uses it if it is higher than the next patch.

## The cluster it runs on
The owner's own cluster: one controller VM, a few Linux nodes (a small 4 GB test VM, a large-RAM CPU server),
a Linux GPU desktop and a Windows GPU desktop, up to about 10 machines eventually, a couple of them Macs
(Apple Silicon and Intel). Names, addresses, login and hardware are kept out of this public repo, in the
private project artifact "Outpost home network layout" (https://claude.ai/artifact/2N8RKWgm4G5TZePPmbBXJ5).
Nothing here can be reached from a cloud build box; test on these machines by hand where noted in
`testing/README.md`. Use example values (192.0.2.x, `example.local`, `admin`) in docs, UI text and tests.

## Commands
```sh
sh testing/run_all.sh                    # gofmt check, vet, unit tests, JS syntax, five-platform build (also: race, e2e, all)
sh testing/run_all.sh test               # unit tests only, about 3 min; plain `go test ./...` takes about 25
sh build.sh                              # all 5 platforms into ../dist/outpost-<version>/bin
sh winres/gen.sh                         # regenerate rsrc_windows_amd64.syso after bumping Version
sh testing/e2e/run.sh up                 # full local rig with stub Claude + fake llama-server
sh scripts/gen_notices.sh                # regenerate THIRD_PARTY_NOTICES.txt from vendor/ and bundled/
```
CI (`.github/workflows/ci.yml`) runs `fast`, `race`, the Go tests on Windows (`windows`; rules in `testing/README.md`, "Tests on Windows") and an informational `govulncheck` on every pull request. `e2e` runs by hand and nightly (`.github/workflows/e2e.yml`).

### Stub rig and e2e runs
- `sh testing/e2e/run.sh up` builds with `-tags e2e` and starts a real controller and node on 127.0.0.1
  (UI https://127.0.0.1:18460, self-signed), a stub Claude API (`mock_claude.py`) and a fake
  llama-server (`fake_llama_server.py`). No model or API key needed. State is in `testing/e2e/run/`
  (git-ignored); `run.sh pw` prints the admin password; `run.sh down` stops everything.
- Browser scripts (`testing/e2e/*.py`, Python Playwright + Chromium) run against the rig with
  `OUTPOST_E2E_DIR=$PWD/testing/e2e/run python3 testing/e2e/<script>.py`. `sh testing/run_all.sh e2e`
  runs the standard set (`E2E_FULL=1`, as nightly, adds every other script but `shots.py`, then `flow.py` and `soak.py`, about 30 minutes more). The table of
  scripts is in `testing/README.md`; add new scripts there.
- The browser scripts pass on plain `main` (checked 2026-11-30: chatpage, chatimages in its `novision` mode,
  chatversions, groups, cad, chatsidebar). `cad.py` needs `openscad` on PATH (`apt-get install openscad`);
  `groups.py` clears the rig's chats, tasks and groups first. If one fails, check against `main` before treating it as a regression.
- Lab testing on the home network (`testing/LAB.md`, `lab_*.py`) is reachable only from there.
`build.sh` targets: linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64, all with
`CGO_ENABLED=0`. Windows is deliberately built **without** `-s -w` and with version info and a manifest
(`winres/`), because stripped, metadata-free Go exes are a common Defender false positive.
`winres/gen.sh` (called by `build.sh`) needs `llvm-rc` and `llvm-cvtres` (Debian/Ubuntu package `llvm`); the generated `rsrc_windows_amd64.syso` is committed.

### Vendoring
All dependencies are in `vendor/` (fyne.io/systray, godbus/dbus/v5, golang.org/x/sys, coder/websocket).
The original build machine could not reach proxy.golang.org, so `scripts/vendor_sync.sh` re-vendors from local
git clones and patches `vendor/modules.txt`. **On a machine with normal network access just run
`go mod tidy && go mod vendor`** and ignore that script. After any vendor/ change run
`sh scripts/gen_notices.sh`: `TestNoticesCoverVendoredModules` fails otherwise (Dependabot Go bumps are handled by `.github/workflows/dependabot-notices.yml`). `go.mod` lists coder/websocket as `// indirect`
although it is imported directly; harmless.

## Release routine
1. Change code; add or update tests.
2. Only for a minor/major release: set the new base in `Version` in `cmd/outpost/proto.go` and run `sh winres/gen.sh`. Otherwise leave it.
3. `go vet ./... && sh testing/run_all.sh test`; run the e2e rig for anything touching tasks, the UI or updates.
4. `sh build.sh`; copy README and source next to `bin/`; zip as `outpost-<version>.zip`.
   GitHub Actions (`.github/workflows/build.yml`) does this on every push to `main`: it runs vet and
   tests, builds the five binaries (unsigned) and creates release
   `v<version>` with the zip and binaries the first time a version appears. It bumps nothing.
5. The owner uploads the five binaries in the web UI (the update bar on the Nodes page, **Details**), updates the controller, then each node.
   Rollback is a button there. The controller finds the version of an uploaded binary through the
   `OUTPOST_BUILD_INFO|<version>|` string (`buildInfo` in `cmd/outpost/proto.go`, regex in `cmd/outpost/update.go`), so `Version`
   must stay a plain string constant.

## Code map (not exhaustive: `CONTRIBUTING.md` has the fuller one; package main lives in `cmd/outpost/`; file names below are relative to it unless marked repo root. `transfer/` and `internal/` packages and the root embed package `outpost` compile into the same binary)
| Area | Files |
| --- | --- |
| Entry, flags, TLS | `main.go` (usage, data dirs, self-signed cert, fingerprint pinning `pinnedTLS`), `proto.go` (wire types, `Version`) |
| Hardening | `controller_auth.go` (lockout, sessions, API tokens), `controller_tls.go` (certificate swap), `controller_ca.go` (the controller's own certificate authority, for a certificate other apps trust: limited by name constraints, issued through the same swap, renewed by itself; nodes never trust it), `backup.go` (encrypted backup, restore, nightly copies), `service_windows.go` (Windows service) |
| Controller | `controller.go` (types, routes in `runController`), `controller_api.go` (persistence, UI state, tokens, node settings, jobs), `controller_nodehub.go` (join, node WebSocket hub, message handling, offline sweeper), `controller_settings.go` (settings, keys), `settings_form.go` (saving the Settings page, one function per group), `controller_jobs.go`, `controller_models.go` (catalog, HF download), `controller_models_nodeops.go` (load/unload on nodes), `controller_models_store.go` (list, resolve, storage modes, release), `controller_models_pool.go` (pooling orchestration), `controller_runtime.go` (llama.cpp builds), `controller_update.go` (releases, node and controller updates, rollback), `admin.go` (PBKDF2 password) |
| Users | `users.go` (accounts in `users.json`, roles admin and user, invite links, sign-in by name, `audit.log`), `userdata.go` (who may call which route: `scopeRule` and `scopeGate` fail closed; owner of each kind of item; per-person state), `placement.go` (hands-off model placement) |
| Messaging | `messaging.go` (bots, linking by code, routes, `messaging.json`), `messaging_acts.go` (alerts, buttons, commands, chat, always as the linked person), `messaging_telegram.go` (Telegram's Bot API), `messaging_discord.go` (Discord's gateway and API); UI in `web/messaging.js`; `OUTPOST_TELEGRAM_URL` and `OUTPOST_DISCORD_URL` redirect them |
| Hermes and OpenClaw | `sealed.go` (state, routes, what an app is: `sealedKind`), `sealed_hermes.go` and `sealed_openclaw.go` (what differs), `sealed_install.go` (download, trial, switch, going back), `sealed_run.go` (one sealed systemd unit per account and the sockets it gets), `sealed_box.go` (Outpost's helper in the unit), `sealed_web.go` (their pages on ports 8446 and 8447), `sealed_zone.go` (their time zone), `internal/ociimage` (registry client and unpacker for container images); UI in `web/apps.js` |
| Tasks | `agent.go` (agent mode: tool loop, fixer, investigate subtasks), `tasks.go` (task model and persistence), `tasks_http.go` (handlers, repo listing, zip), `tasks_calls.go` (model calls, cost cap, node selection), `tasks_plan.go` (planner), `tasks_dispatch.go` (dispatch loop `executeTask`), `tasks_fix.go` (test and fix rounds), `tasks_models.go` and `task_loans.go` (a model per node for a task: the node's saved load settings note the loan and what it ran before, and one check, `loanPass`, puts models back, also after a restart), `tasks_review.go` (peer review), `tasks_chat.go` (conversation: messages, questions, steering, follow-up rounds), `cad.go` (New 3D model page: OpenSCAD written by a chat model, rendered to STL on an exec node; viewer in `web/viewer3d.js`), `llm_alias.go` (names for the `internal/llm` types and functions used across main), `llm_openrouter.go` (OpenRouter key and model-list handler) |
| Node | `node.go` (connect, jobs, exec, file transfer, pause, node lock), `node_child.go` (a server program the node started: its one `Wait`, its stop), `node_end.go` (how a node ends: `Node.end` for Quit, stop signals and the built-in node), `node_leftovers_*.go` (server programs that a crashed node left), `node_llama_state.go` (what the chat model is doing, in one word: `stateLocked`, `look`), `node_gpu.go` (who gets the graphics card: `takeGPU`, one row of tickets for both chat engines, `smallServers`), `node_gpulook.go` (looks for a missing graphics card again; `gpu_unused.go` is the controller side), `node_kvcache.go` and `kvcrypt.go` (encrypted chat caches: llama-server slot save and restore, key per chat from `controller_kvcache.go`), `node_llama.go` (paths, downloads, llama-server supervision, chat), `node_engine.go` (a model server the node's owner attached with `outpost engine attach`, such as vLLM or Strata: used instead of llama-server; controller guards in `controller_engine.go`), `node_vllm.go` (optional vLLM engine that Outpost installs with `uv` into `engines/vllm/` and supervises: `vllm serve` for Hugging Face folder models, updates with fallback, idle unload; controller side in `controller_vllm.go`, which also adds folder models to the library and checks PyPI, `OUTPOST_PYPI_URL` redirects that), `node_runtime.go` (runtime install), `node_models.go` (model files), `node_llama_idle.go` (idle unload), `node_llama_util.go` (autoload, checks, model fetch), `node_rpc.go` (ggml-rpc-server for memory pooling), `node_update.go`, `node_control.go` (127.0.0.1 control server for the tray), `hw*.go` (CPU/RAM/GPU detection, Windows via DXGI/PDH/registry, no cgo) |
| Tray | `tray.go` (loop), `tray_linux.go` (StatusNotifierItem/DBusMenu), `tray_windows.go` (Win32), `tray_icon.go` (icons drawn in code), `tray_other.go` |
| Install, update, restart | `install*.go` (systemd on Linux; Windows Run key and autostart), `update.go`, `relaunch_unix.go`, `relaunch_windows.go`, `container.go` (in the container image, `container/`, the image alone decides the version) |
| Web UI (repo root) | `web/index.html`, `web/style.css` and plain script files loaded by `<script>` tags in order, no build step, no modules: `theme.js` (in `<head>`, applies the chosen theme before the page draws) and `guard.js` (unsaved-changes guard, drafts) first, then `app.js` (helpers, sign-in, routing, polling; shared by the rest), then one file per page or area (`confirm.js`, `groups.js`, `new-task.js`, `project.js`, `chat.js`, `askcard.js`, `thread.js`, `nodes.js`, `models.js`, `updates.js`, `spending.js`, `settings.js`, `dialogs.js`, `tools.js`, `images.js`, `viewer3d.js`, `cad.js`, `filebeside.js` (a file beside its thread, before `fileview.js`), `threadstep.js` (next thread, pins), `programs.js` (connectors that are programs, before `connectors.js`)) and `boot.js` last (it starts the UI). They share globals, so a new file must be added to `index.html` in the right place (`web_scripts_test.go` checks that); embedded with `go:embed web`, dark mode, sidebar shell, mobile drawer |
| Packages | root `outpost` package (`embed.go`, `embed_linux_amd64.go`: embeds `web/`, `LICENSE`, the notices and libgomp, because `go:embed` cannot reach upward), `internal/pdf` (the PDF reader, for untrusted files, run in the `pdf-text` child), `internal/gguf` (GGUF header parser and `Shape`, used by the controller as `ModelShape`; `gguf_controller.go` reads headers from the model store or Hugging Face), `internal/llm` (Claude and OpenRouter clients, prices, request/response and tool types, file-block parsing; takes the key as an argument and streams text to a small `Sink` interface that the live view implements), `internal/toolscript` (the `tool_script` chat tool: a Starlark interpreter for short scripts that call the chat's tools, run in a child process `script-child` that the controller can end; chat side in `chat_script.go`, every call goes through `dispatch` in `chat_tools.go`), `internal/sandbox` (exec sandbox: policy, Linux Landlock/seccomp child, Windows Job Object; the node re-runs its own binary as `sandbox-child`, dispatched in `main.go`, and `sandbox_alias_test.go` has the `TestMain` that lets main's tests do the same), `internal/platform` (per-OS helpers: free disk, process groups, `osInterrupt`, Windows RAM, the `node.lock` file lock, the Windows firewall rule text; `hw*.go`, the launcher in `relaunch_*.go` and the firewall migration stay in main because they use wire types and the update code), `transfer/` (peer file server) |
| Bundled (repo root) | `bundled/linux-amd64/libgomp.so.1.gz` (+ licence): needed by llama.cpp's Linux builds, missing on minimal installs |
| Test builds | `e2e_hook.go` (build tag `e2e`: `OUTPOST_TEST_HF` redirects Hugging Face), `drill_e2e.go` (same tag: `GET /api/debug/drill`, the controller's inside counts for `testing/cluster_drill.py`); `OUTPOST_ANTHROPIC_URL` and `OUTPOST_GITHUB_API` redirect the Claude and GitHub APIs |

## Things that bit before (do not repeat)
- **`exec.Cmd.Wait` may only be called once**; a second `Wait` hangs forever. Every server program a node starts is a
  `child` (`node_child.go`), which owns the one `Wait`; everything else waits for its `exited` channel.
- **Windows cannot replace a running exe.** The node runs under a launcher: `launchNewest` and
  `runChildLoop` (`OUTPOST_CHILD=1`), child exit code 75 means relaunch the newest version
  (`relaunchExitCode`, which must never change: the launcher is the installed exe and can be releases older than
  its child), 76 means a deliberate quit (`quitExitCode`), any other code ends the launcher. On Linux 75 is the quit
  code named in the systemd units (`exitQuit`). In 0.6.0 a non-child `relaunch()` ran the child loop inside the old process, leaving
  two live nodes with the same ID; 0.6.1 spawns a fresh process and exits instead, and both modes take a
  per-data-dir lock (`acquireNodeLock`, `node.lock`). Never run the child loop inside the process that is
  being replaced.
- A node that was updated by the buggy 0.5.0/0.6.0 launcher needs a one-time manual restart onto 0.6.1.
- Pooled pipelines are cancellable (`pipelines map[string]*pipeline`); unloading a pool cancels its pipeline.
  A helper restart used to leave the main node without a model; covered by tests.
- Review prompts must not repeat the current file contents (`subtaskPromptWith(withCurrent=false)`).
- Do not use `pkill -f` in scripts that run from the same shell; match by exact executable name
  (see `testing/e2e/stop_all.sh`).
- Join codes are single use and expire; "New code" cancels the previous unused code (`handleNewToken` with `replace`).
- Playwright selectors: starter cards also contain words like "Python"; scope with `.opt >> text=...`.

## Rules for Claude Code work here
- **Never edit `const Version` for a patch.** `docs/ROADMAP.md` is the single roadmap and feature list (merged with the old features list on 2026-11-30); since 2026-11-30 Claude Code work may and should edit it in the same PR as the change: for new work add a file `docs/roadmap/<name>.md` (no numbered rows: the table is frozen at 73 so parallel PRs don't conflict; format in `docs/roadmap/README.md`), for older rows update the row (and its note under "Built since 0.8.0"), mark dropped ideas under "Dropped", and name the rows or items changed in the PR description.
- **Single binary, no runtime dependencies.** Nodes keep no job data after a job, with one exception the owner chose on 2026-12-10: a chat's prompt cache may be kept on a node when it is encrypted with a key of that chat's own that only the controller holds, and it is deleted when the chat is deleted, or when the model unloads if chat caches are set to session only (`node_kvcache.go`). Models and the agent binary are fine. Nothing else from a job may stay on a node, and a chat cache must never be written to a node's disk unencrypted or with its key.
- **No home-lab specifics** (IPs, subnets, hostnames, logins) in code, scripts, docs, tests or commits;
  use `192.0.2.x`, `example.local`, `admin`, and keep real values overridable defaults.
- **Favour reliability over new features.** Add a setting only if a wrong default costs real time, money or data.
- **Say plainly what is untested.** Windows (service, tray, updates, Defender), macOS (the owner's Mac is Intel)
  and the real cluster cannot be tested from a cloud build box; list them in the PR.
- **UI wording, components and tokens follow `docs/DESIGN.md`** (checked by `cmd/outpost/web_terms_test.go`).
- **UI changes need a mockup first**, then the built UI shown before merge. A mockup is ONE self-contained
  HTML file with each image beside its notes (no PDF, no loose PNGs). UI is desktop first, clean, space
  efficient, and must work with more than 10 nodes. Check light, dark and phone width; screenshots of
  the built UI come from the e2e rig (Playwright).
- Update the matching `docs/` topic page for user-visible changes.
- **Git:** work on a branch, open a PR automatically when it is ready (attribution block per the project
  instructions), and merge when done unless it is a UI the owner wants to see first. Text-only changes
  (docs, CLAUDE.md) can be merged right away. **Open PRs against `dev`, not `main`** (owner's decision 2026-12-05): every push to `dev` builds a branch prerelease (`Build branch`) that the owner's nodes follow in the Updates tab, and `promote.yml` moves `main` up to `dev` nightly (from about 6 PM Indianapolis, GitHub often starts it hours late) to the newest dev commit whose CI passed at least 3 hours ago (newer commits still in CI wait for the next night); only then does CI stamp the version and build the stable release. A fix that must reach everyone at once goes to `dev` too, then run the Promote workflow by hand. Never push to `main` directly.

## Status
- **Now (2026-12-05):** base version 1.0.0, every roadmap row from 25 to 73 built (row 24, authenticated pooling, is the only proposal left), multi-user accounts, chat cluster tools and the command line client shipped. All of it is untested on the real cluster, real Windows and real Macs unless a row says otherwise. The sections below are history. `CONTRIBUTING.md` has the current code map and the doc-drift check (`docs_drift_test.go`: links, named files, env vars, routes, e2e script table).
- v0.8.0 is one combined release: roadmap rows 5 to 23 (the features originally grouped as 0.8, 0.9, 1.0 and 1.1) on top of 0.7.3, kept under 0.8.0 at the owner's request. Gaps and deviations are listed in `docs/ROADMAP.md` ("0.8.0 build notes"). **Everything in it is untested on the real cluster**, and the Windows (PowerShell test runs, Go install) and macOS (LaunchAgent) parts are untested on real machines. New code is in `routing.go`, `bestofn.go`, `tasks_autoresume.go`, `tasks_rounds.go`, `tasks_live.go`, `notify.go`, `projects*.go`, `attachments.go`, `model_fit.go`, `controller_peers.go`, `node_peer.go`, `transfer/`, `install_launchd.go`, `toolchain.go`, `controller_toolchain.go`, `controller_files.go`, `node_artifacts.go`, `codeindex.go`, `agent.go`, `tasks_images.go`, `visual.go`, `instructions.go`, `weblookup.go`.
- v0.7.3 adds OpenRouter as a second cloud planner (`internal/llm/openrouter.go`); the live OpenRouter API is **untested** (no key in the build environment), only a stub (`OUTPOST_OPENROUTER_URL`).
- v0.7.1 sends task work to the node with the biggest loaded model first and gives fix rounds memory of earlier rounds plus test-named files first.
- v0.7.0 adds rows 1 to 4 of the roadmap (see `docs/ROADMAP.md`); the Windows service, Defender exclusion and signing are **untested on real Windows**.
- v0.6.1 was built and was verified on Linux (update, restart, lock). **Windows 0.6.0 to 0.6.1 self-update
  is untested on real Windows**; the owner was about to try it and may report `node.log`
  (`C:\ProgramData\outpost\node\node.log`). Defender can still block web-UI updates of an unsigned exe;
  the documented workaround is `Add-MpPreference -ExclusionPath 'C:\ProgramData\outpost'`.
- The tray icon exists for Linux (desktop sessions) and Windows; macOS has a root LaunchDaemon plus a menu bar item drawn by an embedded `osascript` helper (`tray_darwin.js`, never run on a real Mac).
- Next: the owner tries the newest release on the cluster and reports what breaks.
