# Outpost

Self-hosted distributed local-AI cluster, written in Go as **one binary** with two modes:
`controller` (web UI, planning, job dispatch, model and release storage) and `node` (runs
llama.cpp, runs commands, keeps no job data except encrypted chat caches, see the rules below). The base version is `const Version` in
`cmd/outpost/proto.go`; CI stamps releases higher.

The owner uses it to fan programming tasks out across their home machines, as a supplement to Claude Code.
You describe a task in the web UI; a planner (Claude API, or a local model on a node) splits it into
subtasks, asks questions if unclear, shows a plan to approve; nodes write the files in parallel; the
controller reviews, runs tests on an exec-enabled node, fixes failures, and offers a zip.

Open only what the job needs, by searching first: user-facing behaviour is in the topic pages that `docs/USER-GUIDE.md`
lists, data folders, node connection, task lifecycle and update flow in `docs/ARCHITECTURE.md`, and what was built,
proposed or dropped in `docs/ROADMAP.md` (frozen table) and `docs/roadmap/` (one file per item).

## Owner preferences (standing)
- **Version numbering is automatic.** Every push to `main` is built as the next patch after the latest `v*` tag, and after
  patch 19 the minor rolls (0.8.19 -> 0.9.0), stamped at build time by `.github/next-version.sh` and `OUTPOST_VERSION` in
  `build.sh`, with nothing committed back. Never edit `const Version` for a patch. It is only the base: a minor bump is made
  there by hand and needs no sign-off; a **major** bump (2.0.0) only at the owner's say-so. Two-digit components (0.10.0)
  are fine, so compare versions numerically, never as strings.
- Keep Outpost **self-contained in the binary** (without making it huge) so updates and rollbacks stay easy.
  Zero runtime dependencies on nodes except what Outpost installs itself (llama.cpp builds, bundled libgomp).
- Hands-off flow: the owner approves a plan, nodes work, the finished output is downloadable from the web UI.
- Linux machines use a single admin login (kept in the private project artifact, not in the repo).
- The Add-node command shown in the UI must be a single paste with no scp line:
  `sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install node --join TOKEN`
- Update the matching topic page under `docs/` for every user-visible change, and `README.md` only if the short overview changes.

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
- `cad.py` needs `openscad` on PATH (`apt-get install openscad`); `groups.py` clears the rig's chats, tasks and groups first.
  If a script fails, check it against `dev` before treating it as a regression.
- Lab testing on the home network (`testing/LAB.md`, `lab_*.py`) is reachable only from there.
`build.sh` targets: linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64, all with
`CGO_ENABLED=0`. Windows is deliberately built **without** `-s -w` and with version info and a manifest
(`winres/`), because stripped, metadata-free Go exes are a common Defender false positive.
`winres/gen.sh` (called by `build.sh`) needs `llvm-rc` and `llvm-cvtres` (Debian/Ubuntu package `llvm`); the generated `rsrc_windows_amd64.syso` is committed.

### Vendoring
All dependencies are in `vendor/` (fyne.io/systray, godbus/dbus/v5, golang.org/x/sys, coder/websocket).
After a change run `go mod tidy && go mod vendor`, then `sh scripts/gen_notices.sh`, or `TestNoticesCoverVendoredModules`
fails (`.github/workflows/dependabot-notices.yml` does it for Dependabot). `scripts/vendor_sync.sh` is only for a machine
that cannot reach proxy.golang.org.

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

## Finding code
Package main is in `cmd/outpost/`, one file-name prefix per area; the web UI is plain scripts in `web/` (no build step, no
modules, shared globals, loaded in order by `index.html`). To find a file, search `docs/CODE-MAP.md` (by area, in detail) or
"Where things are" in `CONTRIBUTING.md` (by prefix) for the word you need; don't read either in full. Before code that locks,
saves or starts a program, read "Concurrency rules" in `CONTRIBUTING.md`.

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
- **Roadmap:** new or changed work gets its own file `docs/roadmap/<name>.md` in the same PR (format in
  `docs/roadmap/README.md`). The numbered table in `docs/ROADMAP.md` is frozen: never add a row; for older rows update the row
  and its note, and mark dropped ideas under "Dropped". Name the items changed in the PR description.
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
