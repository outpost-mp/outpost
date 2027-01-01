# Contributing to Outpost

Outpost is one Go binary (`outpost controller` and `outpost node`) with a plain-JavaScript web UI
embedded in it. This page is for someone who wants to change the code. For what the program does,
start with the [README](README.md) and the [user guide](docs/USER-GUIDE.md); for how the pieces fit,
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md); for what is built, planned or dropped,
[docs/ROADMAP.md](docs/ROADMAP.md).

## Set up and check your work

You need Go (the version in `go.mod`) and `sh`. All dependencies are in `vendor/`, so a build needs
no network. Nothing else is needed for the unit tests.

```sh
go vet ./... && go test ./...            # unit tests (a few minutes)
sh testing/run_all.sh test               # the same unit tests, spread over all processor cores
sh testing/run_all.sh                    # what CI runs first: gofmt, vet, tests, JS syntax, five-platform build
sh testing/run_all.sh race               # the same tests with the race detector (needs gcc)
sh testing/e2e/run.sh up                 # a real controller and node on 127.0.0.1 with a stub Claude and a fake model
sh testing/run_all.sh e2e                # the browser scripts against that rig (needs Python Playwright)
sh build.sh                              # all five platforms (linux and darwin amd64/arm64, windows amd64)
```

`testing/README.md` describes the rig and every browser script. Pull requests run `fast`, `race`,
the Go tests on Windows ("Tests on Windows" there) and an informational `govulncheck`; the browser scripts run nightly and by hand.

## Where things are

The program is `package main` in `cmd/outpost/`. Files are grouped by name prefix. Each controller
or node area has its own prefix, and each test file sits beside the file it tests.

| Prefix or file | What lives there |
| --- | --- |
| `explain.go` | Error texts: advice for system and network causes, the answers many routes share (rules in `docs/DESIGN.md` section 8) |
| `main.go`, `proto.go` | Commands and usage, TLS and fingerprint pinning, the wire types between controller and node, `const Version` (the base only; CI stamps the real one) |
| `controller.go`, `controller_*.go` | The controller: routes (`runController`), state and persistence, node WebSocket hub (`controller_nodehub.go`), models and runtimes, updates (`controller_update.go`, `controller_ghupdate.go`), pooling, TLS swap, the one-paste installer (`controller_install.go`) |
| `controller_auth.go`, `sessions.go`, `users.go`, `userdata.go`, `trustedproxy.go` | Sign-in, lockout, sessions, API tokens, accounts and roles. `userdata.go` decides which route a plain user may call (`scopeRule`); anything not listed there is refused |
| `api_openapi.go`, `openapi.json` | The OpenAPI description of the chat, task and model routes, served at `GET /api/openapi.json`; `api_openapi_test.go` holds it to the router, the access table and the handlers |
| `tasks*.go`, `agent*.go`, `routing.go`, `bestofn*.go` | Tasks: model, planner (`tasks_plan.go`), dispatch loop (`tasks_dispatch.go`), review, test and fix rounds, the agent tool loop, routing by node speed and model |
| `chat*.go`, `cluster_tools.go`, `ssh_servers.go`, `ssh_chat.go`, `openai_*.go`, `anthropic_api.go`, `ollama_api.go`, `mcp_server.go` | Chat, its tools and commands, and the OpenAI, Anthropic, Ollama and MCP endpoints |
| `projects*.go`, `project_*.go` (the project chat and its threads: `project_threads.go`, `project_threads_coord.go`, `project_work.go` (tasks and research in threads), `project_forward.go` (what is passed into a thread), `project_ask.go` (question cards), `project_owner_words.go` and `project_owner_limits.go` (the owner's own words for the planner, and plans that go against them), `project_open_ask.go` (work that waits for an answer the owner owes), `action_blocks*.go` (reading the blocks a model writes), `project_known.go` (a question the owner answered before, and a decision as a memory), `project_status_post.go` (the grouped post), `projects_samefiles.go` (tasks with the same files wait for each other), `project_catchup.go` (one catch-up after being away, and notifications of what waits)), `attachments.go`, `stash*.go`, `memory.go` | Projects, their conversations and threads, git export, Artifacts (called stash in the code, its data folder and `/api/stash`), memory |
| `repo_skills.go`, `repo_skills_task.go`, `web/reposkills.js` | Skills in a project's own files (`.claude/skills`): reading them, the owner's approval by content hash (`skills.json`, `skills-approved/` in the project's folder), the chat tool `repo_skill`, their text in task prompts |
| `node.go`, `node_*.go`, `hw*.go` | The node: connection, jobs, command execution, llama-server and stable-diffusion supervision, model files, peer copies, storage, hardware detection |
| `install*.go`, `service_windows.go`, `relaunch_*.go`, `tray*.go`, `update*.go` | Services (systemd, Windows service, macOS LaunchDaemon), tray icons, self-update and rollback |
| `backup.go`, `internal/store` | Encrypted backups, safe file writes. For new code: `createTemp` and `renameSynced` for a file, `syncTree` and `SwapDir` for a folder, `removeForGood` to delete one, and `settle` (`asyncwrite.go`) before answering when the write runs in the background; to read state, `loadItem`, `loadItems` and `loadList` (`state_read.go`: second copy, notice, `.bad`), never a bare `os.ReadFile` whose error is dropped, and `keepNoOld` or `writeFileAtomicTwice` for a list where a removed entry must not come back; `testing/crash_drill.py` tests it |
| `unsaved.go`, `internal/store/unsaved.go`, `diskroom.go` | Full disks: saves kept in memory until the disk takes them (`keepFile`), refusing what can be done again later (`canSave`), room that is always left (`roomFor`, `watchRoom`) |
| `cli.go`, `cli_nodes.go`, `cli_models.go`, `cli_saved.go`, `cli_ask.go`, `cli_exec.go`, `cli_extra.go`, `doctor.go`, `diagnostics.go` | The command line client (`outpost status`, `task`, `saved`, `nodes`, `models`, `projects`, `ask`, `exec`, `spending`, `updates`, `completion`), `outpost doctor`, diagnostics download |
| `cad.go`, `imggen.go`, `gen_input.go`, `picture_models.go`, `research.go`, `weblookup.go`, `websearch.go`, `visual.go` | 3D models, image generation, research mode, web look-ups, screenshots for visual review |
| `import_apps.go`, `internal/importer`, `web/importapps.js` | Import from other AI apps: the readers save nothing and start nothing; what the person picked is saved by `import_apps.go` |
| `internal/llm` | Claude and OpenRouter clients, prices, request and tool types |
| `internal/toolscript` | The interpreter behind the `tool_script` chat tool (vendored Starlark). The controller runs its own binary as `script-child` for each script and ends it when it will not stop; tool calls come back over a pipe (`cmd/outpost/chat_script.go`) |
| `internal/sandbox` | The command sandbox (Linux Landlock and seccomp, Windows job object). The node runs its own binary as `sandbox-child` |
| `internal/pdf` | Reads the objects, fonts and encryption of a PDF (once a copy of ledongthuc/pdf); the text of a page is put together in `cmd/outpost/docextract_pdf*.go` |
| `internal/gguf`, `internal/platform` | GGUF header parsing, per-OS helpers (disk, process groups, node lock, firewall text) |
| `transfer/` | The peer file server on port 8444 |
| `web/` | The UI: plain script files loaded in order by `index.html` (`theme.js`, `guard.js`, `app.js`, one file per page, `boot.js` last). No build step, no modules. A new file must be added to `index.html` (`web_scripts_test.go` checks) |
| `speech.go`, `node_speech.go`, `web/speech.js` | Dictation and audio files: the controller route and node job `transcribe` (`speech.go`), the node-side speech server (`node_speech.go`, the embedding server with an audio projector) and the browser recording, WAV pieces and chat chips (`speech.js`) |
| `controller_ca.go` | The controller's own certificate authority: issuing and renewing the certificate other apps trust |
| `messaging*.go`, `web/messaging.js` | Telegram and Discord: bots, links, and what a phone may see and do |
| `sealed*.go`, `internal/ociimage`, `web/apps.js` | Hermes and OpenClaw installed by the controller: download, one sealed copy per account, updates, their web pages. What differs between them is in `sealed_hermes.go` and `sealed_openclaw.go` |
| `embed.go`, `bundled/` | The root package that embeds `web/`, the licence, the notices, libgomp and libatomic |
| `docs/`, `testing/`, `scripts/`, `.github/` | Documentation, the rig and lab scripts, helper scripts, CI and release workflows |

A longer list by area is in [docs/CODE-MAP.md](docs/CODE-MAP.md). `CLAUDE.md` holds the rules in a form aimed at AI coding tools, with the owner's
standing preferences. It is checked into the repository and worth a read.

## Rules that keep the project working

- **One binary, no runtime dependencies.** Nodes keep no job data after a job, with one exception the owner chose on 2026-12-10: a chat's prompt cache may be kept on a node when it is encrypted with a key of that chat's own that only the controller holds, and it is deleted when the chat is deleted, or when the model unloads if chat caches are set to session only (`node_kvcache.go`). Models, llama.cpp
  and the Outpost binary are fine. Do not add a dependency without vendoring it: run
  `go mod tidy && go mod vendor` and then `sh scripts/gen_notices.sh`, or `TestNoticesCoverVendoredModules` fails.
- **Do not edit `const Version` for a patch.** CI numbers every merge to `main`. Only the owner
  makes a major bump.
- **No home-lab specifics** (real addresses, host names, logins) anywhere in the repository. Use
  `192.0.2.x`, `example.local` and `admin` in docs, UI text and tests, and keep real values overridable.
- **Reliability over features.** Add a setting only if a wrong default would cost real time, money or data.
- **Say what is untested.** Windows, macOS and a real GPU cluster cannot be tested in CI. Say in
  the pull request which parts you could not run.
- **Docs travel with the code.** Update the matching page under `docs/` for any user-visible
  change, and the roadmap: a new feature or decision is its own file `docs/roadmap/<name>.md` (front matter holds title, status, size and how it is tested; see `docs/roadmap/README.md`). The numbered table in `docs/ROADMAP.md` is frozen, so never add a row or a number; `roadmap_manifest_test.go` checks.
- **UI changes** need a mockup first (one self-contained HTML file), must work desktop-first,
  in light and dark, on a phone, and with more than ten nodes.

### Concurrency rules (a mistake freezes the controller)

- Never take `t.mu`, `ch.mu`, `p.mu` or `c.chatMu` while holding `c.mu`. The order is
  `convCreateMu`, then `chatMu`, then `ch.mu`, then `p.mu` and `c.mu`.
  `TestLockOrder` (`lockcheck_test.go`) reads the source and fails on a violation.
- Never save a file while holding `c.mu`, or a lock that is taken while `c.mu` is held: a disk can stall for half a
  minute. Hand the contents to `c.files.write` and, once `c.mu` is free, wait for them (`settle`, `usersSavedNow` and the
  like) before you answer. Settings are changed with `saveSettings`. `TestNoSavingUnderMainLock` (`saveguard_test.go`)
  fails otherwise.
- A panic in the controller ends the program with a report (`crash.go`); do not `recover` and carry on, because
  the code that failed may still hold a lock. A deferred clean-up that takes a lock begins with
  `if p := recover(); p != nil { defer crashAfterCleanup("what", p)() }` (for `defer c.x()`, at the top of `x`):
  it still runs and passes the panic on, but ends the program if it is stuck. `TestCleanupThatLocksChecksForACrash`
  fails otherwise. Work on one item that must end alone goes through `c.crashSurvived`, passing the item's lock.
- `exec.Cmd.Wait` may only be called once. Supervisors own an `exited` channel that `watch()` closes
  after `Wait`; `stop()` waits on it.
- Code on a node that starts a server program asks `n.leavingErr()` before it starts it and again in the
  locked step that makes the process known to its manager: a node that is being updated or restarted
  has stopped its servers, and one started after that outlives the process.
- Tests wait for the thing itself, not for a fixed time, and what a test starts ends before it does:
  "Tests that fail at random" in `testing/README.md`.
- A fault that needs two things in one order is tested by making that order happen, not by waiting
  for it: stop the code at a named point (`llamaMgr.at`, nil outside tests) and let the other thing
  happen there, as `node_timing_test.go` does.
- Anything a plain user can reach needs a line in `scopeRule` (`userdata.go`); check the owner of
  the item, not only that the person is signed in.
- On Windows a running exe cannot be replaced. Never run the node's child loop inside the process
  that is being replaced; see `relaunch_windows.go` and `docs/ARCHITECTURE.md`.

## Doc checks

`docs_drift_test.go` runs with the other unit tests and fails when a doc and the code disagree
in a way a machine can see: a markdown link that goes nowhere, a file named in backticks that does not exist,
an `OUTPOST_*` variable or an `/api` or `/v1` route that nothing reads or serves, or a browser script missing from `testing/README.md`. If it fails after your change, fix the doc. If a name is a
deliberate example, add it to the allow-lists at the top of the test file. It cannot tell whether a sentence is
still true, so read the page you are changing.

## Pull requests

Work on a branch and open a pull request against `dev`. A nightly workflow promotes `dev` to `main` (the stable release) once CI is green; every push to `dev` is also built as a prerelease you can follow from the Updates tab. Keep it to one change, describe what you
ran and what you could not, and name the roadmap items you added or changed. CI must be green before it merges.
By contributing you agree that your work is under the project's licence
(`AGPL-3.0-only`, see [LICENSE](LICENSE)). Security problems go through [SECURITY.md](SECURITY.md), not a public issue. Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).
