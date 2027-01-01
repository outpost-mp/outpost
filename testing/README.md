# Testing

## Run everything
One entry point, `sh testing/run_all.sh`:

| Command | What it runs |
| --- | --- |
| `sh testing/run_all.sh` (or `fast`) | A `gofmt` check, `go vet`, all unit tests, `node --check` on every `web/*.js`, and a build for all five platforms. |
| `sh testing/run_all.sh test` | Only the unit tests. `cmd/outpost` has over 2,000 that run one after another and share package variables, so `testing/split_test.sh` deals them out to several processes (on Linux without `-race`, three per processor, at most 16 and one per GB of free memory, because the tests mostly wait; otherwise one per processor, at most 8; `SPLIT_JOBS` changes that). With four processors the whole package takes about 3 minutes this way, against about 25 for a plain `go test`, so run the whole package with this. The names come from the compiled tests, so a new test is always included, and the run fails if a process did not start every test it was given. It prints only the failed tests' output and the 15 slowest tests. `SPLIT_KEEP=dir` keeps the full logs. A single test is still quickest with `go test ./cmd/outpost -run TestName`. |
| `sh testing/node_check.sh` | `fast` for a task on a Linux node, inside the command sandbox: set it as the test command of a project that works on this repository. It prints the tests it leaves out, which only GitHub's checks run. |
| `sh testing/run_all.sh race` | The same tests with the race detector (needs gcc). CI shares them between three machines with `RACE_PART=1/2`, `2/2` (the halves of `cmd/outpost`) and `rest` (the other packages). |
| `sh testing/run_all.sh e2e` | Starts the local rig, runs the standard set of browser scripts (the `scripts=` list in `run_all.sh`; each is described below), stops the rig. Needs Python Playwright; it stops with an error if that is missing instead of skipping. `E2E_FULL=1` (the nightly run) adds every other browser script except the `shots.py` helper, then `flow.py` (about 4 minutes) and `soak.py`; about 100 minutes in all. `E2E_PART=1/2` and `2/2` share the scripts between two machines, every other one each. |
| `sh testing/run_all.sh perf` | The controller under 10, 50, 100, 200 and 1,000 simulated nodes (`cmd/outpost/perf_nodes_test.go`, build tag `perf`, about a minute; `OUTPOST_PERF_NODES` and `OUTPOST_PERF_SECONDS` change the sizes and run length). Each node is a real WebSocket client sending a heartbeat every second while pages read `/api/state` and `/api/models` and three tabs hold the state stream; then every node drops and reconnects at once. It prints one line per size (latencies, stream bytes, main-lock wait, CPU, heap, goroutines) and fails at 100 nodes or fewer on a slow `/api/state` or `/api/models`, a main-lock wait over 50 ms in steady state or 1 s during the reconnect, more than 10 s to reconnect, heap growth over 50 MB or leftover goroutines. The nightly E2E workflow runs it in a job of its own. |
| Simulated nodes on a running controller | `TestSimulatedCluster` (`cmd/outpost/perf_sim_test.go`, tag `perf`) joins `OUTPOST_SIM_NODES` nodes to the controller at `OUTPOST_SIM_URL` with real join codes, for `OUTPOST_SIM_SECONDS` (0: until it is stopped). `OUTPOST_SIM_PW` is the admin password and `OUTPOST_SIM_MODELS` the number of models per node. The nodes send heartbeats, answer chats at once and download updates; `SIGUSR1` cuts every connection. For trying pages, updates and API calls by hand at any size: `go test -tags perf -run TestSimulatedCluster -timeout 0 ./cmd/outpost`. |
| `perf`, second part | The controller with years of data (`cmd/outpost/perf_years_test.go`): it writes a folder of about 1.1 GB (8,000 chats, four of them with 4,000 messages, 5,000 tasks, 60 projects, 12 Artifacts folders, 10 nodes), loads it and times start-up, a pushed state, search, and opening and saving a long chat, with limits. To start a real controller on such a folder: `OUTPOST_YEARS_DIR=/tmp/years go test -tags perf -run TestWriteYearsFolder ./cmd/outpost`, then `outpost controller --data /tmp/years`. |
| `perf`, last part | What Outpost uses while nobody uses it (`testing/idle_use.py`, Linux, about a minute and a half, also by itself): six small clusters on 127.0.0.1 (empty, one node, a loaded model, 10 nodes with a page open, the same in a background tab, 200 nodes with a page open) are left alone for 40 seconds; it fails when processor time, wake-ups, disk writes, memory or what the page is sent passes its limit, about three times what was measured. `BIN=<build made with -tags e2e>` measures another build. |
| `perf`, third part | An Artifacts folder with 20,000 passages and at its limit of 200,000 (`cmd/outpost/perf_work_test.go`): saving, loading, the first search after a new file, a search, removing a file, with limits on the ones a person waits for. |
| `sh testing/run_all.sh late` | Finds tests whose work goes on after they have ended (`testing/late_writes.sh`, see "Tests that fail at random"), about 3 minutes; names after the script (`sh testing/late_writes.sh TestA TestB`) check only those. The nightly run does it at the end of `perf`. |
| `sh testing/run_all.sh fuzz` | Every Go fuzz test in turn, `FUZZ_SECONDS` each (default 30): the document readers (`FuzzExtractDocument` for every file type but PDF, plus `FuzzOffice97`, `FuzzXlsb`, `FuzzIwork`, `FuzzMsg`, `FuzzTar`), model file headers (`FuzzReadShape` in `internal/gguf`), messages from a joined node (`FuzzNodeMessage`) and the bodies of the OpenAI, Anthropic and Ollama style APIs (`FuzzModelAPIBody`). Each test fails on a crash, on an input that takes too long or allocates far more than its size, and on a result the rest of the controller cannot use. Go saves a failing input under that package's `testdata/fuzz/`; commit it with the fix. The nightly E2E workflow runs it in a job of its own. The seeds of every fuzz test also run as ordinary unit tests in `fast`. |
| `sh testing/sealed.sh` | The attack tests of the sealed space for programs nobody checked (`internal/sandbox/sealed_linux_test.go`), as a systemd service with its own cgroup, failing instead of skipping when something is missing. Needs sudo and changes a kernel setting on Ubuntu until the next start, so only on a throwaway machine. CI runs it within `fast`. |
| `python3 testing/container_test.py IMAGE` | The container image in Docker, in under a minute: a controller and a node are joined, replaced, limited, restarted and removed, and a command runs in the sandbox. `.github/workflows/container-test.yml` runs it nightly and on pull requests that touch the image, and `container.yml` before an image is published. |
| `sh testing/run_all.sh all` | `fast`, then `race`, then `e2e`. |

CI runs `fast`, `race`, the Go tests on a real Windows and an informational `govulncheck` on every pull request. `e2e` is run by hand and nightly by `.github/workflows/e2e.yml` (the standard set below); `.github/workflows/soak.yml` runs `soak.py` nightly.
Tests live beside the code they cover and are named for it; a test checks that no new file is named after a pull request number.

## Unit tests
The Linux sandbox tests (`internal/sandbox/linux_test.go`) run real sandboxed commands and skip themselves on kernels without Landlock.
    go vet ./... && go test ./...
    CGO_ENABLED=1 go test -race ./...     # also run on every pull request

Every pull request also runs `govulncheck` (informational: it reports, it does not block).

Every pull request also runs `sh testing/staticcheck.sh` (blocking): staticcheck's bug checks, simplifications and
unused code, at a pinned version. Unused code is judged across Linux, Windows, macOS and the `e2e` and `perf` tags, so
a helper used only on Windows is not reported. A deliberate exception takes a `//lint:ignore <check> <reason>` comment.

`TestLockOrder` (`cmd/outpost/lockcheck_test.go`) reads the package's source and fails when a function
takes a lock it already holds (through a helper such as `c.nodeLabel()` under `c.mu`) or when two places take
the same two locks in opposite orders. Either one freezes the controller. A false alarm goes in
`lockCheckAllow` in that file, with the reason.

`TestNoSavingUnderMainLock` (`cmd/outpost/saveguard_test.go`) reads it the same way and fails when a file is saved, or a
save waited for, while the controller's main lock is held. `cmd/outpost/slow_disk_test.go` shows what that is for: it
stalls the disk in the middle of a save (`store.OnFlushInTests`) and asks for another page meanwhile.

## Mutation testing

`testing/mutate` tests the tests: it breaks the code in thousands of small ways (a condition always true, a `<` that becomes `<=`, a check that is skipped, a statement that is left out, an error that is swallowed), runs the tests against each break, and lists the breaks that no test noticed. All breaks are compiled into one test program per package and switched on one at a time, so trying one takes a second or so, not a build.

**It runs broken code as you.** A sandbox or a clean-up routine that is broken on purpose can write or delete files anywhere you can. Use a machine or container that can be thrown away, never a cluster machine, and a separate copy of the tree. Linux only.

```sh
git worktree add /tmp/mutate-tree HEAD && cd /tmp/mutate-tree
go run ./testing/mutate -list                                     # how many breaks there are, per file
go run ./testing/mutate -files 'controller_auth|userdata'         # every break in the files that match
go run ./testing/mutate -files 'controller_auth|userdata' -retry  # only what went unnoticed, after adding tests
go run ./testing/mutate -since origin/dev                         # only in the lines this branch changed
go run ./testing/mutate -files transfer -retry -tests 'Gone|Half' # as -retry, but run only the tests just added
go run ./testing/mutate -sample 2000 -seed 3                      # a random sample of everything
go run ./testing/mutate -files transfer -report                   # what is known so far, without trying anything
```

The first run also builds and times every test once (a few minutes on 4 cores); `-out` (default `/tmp/outpost-mutate`) keeps that and the results, so a run that was stopped goes on where it was. A break counts as noticed when a test fails twice with it, or hangs. "No test here" means that no test takes a path where the break would make any difference. A break is known by its line, so results go stale when a file changes: use a new `-out` folder after other edits.

`-since` takes a commit, tag or branch, and counts from where this tree left it; changes that are not committed count too. `-tests` goes with `-retry`: thousands of breaks take minutes instead of an hour when only the new tests run, and a break they do not notice keeps its earlier result.

Not every unnoticed break needs a test: a log text, a sort that only makes output tidy, a limit that is off by one and a check that a second check repeats are fine to leave. Ask what a person would lose if the break were real. It is run by hand, before or after work on a risky area; what the first full round found is in `docs/roadmap/mutation-testing.md`.

### Tests on Windows
The `windows` job of CI runs all Go tests on a Windows machine of GitHub for every pull request that changes more than docs or browser scripts, and the lab's nightly run does so on a Windows node. What only passes on Linux is mostly one of these:

- **File modes.** Windows has no "may be run" and no "only for me" (folders are locked with access lists instead). Ask `unixModes()` before a check of a mode.
- **Code for one system** (systemd units, control groups, sealed programs): `unixOnly(t)`, with the reason. Never use it for code that runs on Windows as well: a failure there is a fault.
- **An open file** cannot be moved, replaced or deleted. Close it first, also in the program. `store.RenameOver` waits a moment for a reader.
- **"Not found" also means "a file is in the folder's place"** (`os.ErrNotExist`, where Linux says `ENOTDIR`). Code that passes over a missing file must look whether it is really missing.
- **The clock stands still** for up to 15 ms, so two times can be equal: `>=`, or a wait of 50 ms in the test.
- **Paths.** `/x` is not absolute there (`filepath.IsAbs`), `filepath.Base("/")` is `\`, and a name from a web request or an archive belongs to `path`, not `filepath`.

### Tests that fail at random
A test that fails once in a few hundred runs stops a merge or the nightly release. First ask whether it shows a real fault, as some did (a node that restarted just before a wait began, a program that could not start because its new IPv6 address was not usable yet). Fix that in the code. Otherwise make the test wait for the thing itself; do not raise a limit, skip the test or try it again.

Rules for new tests:

- **Wait for what you check**, with `waitUntil` (it says what it waited for), `waitFor` or `waitChan`; all give a busy machine `testPatience` (20 seconds), which is also the limit for a wait written by hand. A fixed `time.Sleep` before a check is a guess.
- **Judge nothing on less than about a second.** A machine that checks pull requests can stop a process for that long. Where a short limit is what is tested, have the stand-in decide when things happen (a channel, a named point such as `llamaMgr.at`), not the clock.
- **What a test starts ends before the test does.** Go removes `t.TempDir()` as soon as the test ends; a goroutine that saves into it then fails the test with "directory not empty". Wait for the last thing the work does (for a node, its last message), or call the rig's own end (`retireTasksAtCleanup`, `flush`).
- **A rig that makes a controller calls `endWorkAtCleanup`** (`cmd/outpost/settle_test.go`), right after its first `t.TempDir()`. It retires the tasks, then waits for every function of the program that the test set going, and names what does not end. `chatController`, `testController` and `newBonRig` do it, so tests built on them need nothing. A loop that only ends with the controller goes in `endlessLoops`.
- **A save that is booked for later is made at once in tests.** New code that delays a save asks `!asyncStateWrites.get() || controllerClosing.Load()` first, as `saveSoonLocked` in `tasks.go` does.
- **Package variables are put back only after the work that reads them has ended**, or the race detector reports a later test. A setting that work in the background reads (a node's hello, a chat, a timer) is a `swappable` (`cmd/outpost/swappable.go`), changed in a test with `swap(t, setting, value)`.
- **A test that changes shared state puts it back** with `t.Cleanup`: a package variable, local-only mode, the environment, the working folder. `split_test.sh` (and so `run_all.sh` and CI) adds a check after every test of `cmd/outpost` that names the one that did not (`testing/state_check.sh`; it looks at the variables some test assigns, the `swappable`s, the `atomic.Bool`s the program sets, local-only mode, the environment, the working folder, the log's writer and the default transport). A cache that a test only empties goes in `emptied` in `testing/leftovers/main.go`.
- **A time limit on quick code counts its processor time** (`workTime`), not the clock: a busy machine can make one second of work take twelve (Linux only; elsewhere it is the clock).
- **A busy disk is not a fault.** Tests leave out the flush to disk that a save ends with (`store.NoFlushInTests` in `TestMain`), because only a power cut would show a missing one, and on the lab's Windows machine one flush took up to 32 seconds. New code that flushes a file calls `store.Flush`; `TestSavesAreFlushed` checks that it is real. Where a file is still written, count what happened (requests, connections) instead of timing it.
- **No test asks a real service.** Its answer, or its silence, would decide the result.

To find them: `sh testing/run_all.sh late` finds work that outlives its test, every time instead of now and then. `sh testing/leftovers.sh` (by hand, about 5 minutes) finds work of one test that reads a package variable another test changes; what it finds differs a little from run to run. `SPLIT_JOBS=11 sh testing/split_test.sh -race ./cmd/outpost` runs everything with the processor busy.

## End-to-end rig (no model, no API key)
`testing/e2e/run.sh up` builds with `-tags e2e`, starts a real controller and a real node on
127.0.0.1, a stub Claude API (`mock_claude.py`, key `sk-test-key`; it also stands in for Hugging Face with `mock_hf.py`, so a model the controller fetches is the tiny test file) and a fake llama-server
(`fake_llama_server.py`, shipped inside the stub llama.cpp archive in `fixtures/ctl-seed`).
It enables exec on the node and loads the 1 MiB `tiny-test` model. State is in
`testing/e2e/run/` (git-ignored); `run.sh down` stops everything, `run.sh pw` prints the
admin password (chosen through the first-run setup endpoint; it is in `run/pw.txt`). UI: https://127.0.0.1:18460 (self-signed).

Then, with `OUTPOST_E2E_DIR=$PWD/testing/e2e/run`:

| Script | What it does |
| --- | --- |
| `flow.py dark\|light` | Full chat flow: question cards, plan approval, steering note, result, follow-up round. About 3 to 4 minutes, because the fake model sleeps 4 s per call. Screenshots go to `run/chat/`. |
| `steer.py` | Sends a note while the planner is working (a request containing "slow plan" makes the stub take 20 s): the planner finishes its answer, then revises it with the note; a queued note can be removed or sent now (interrupts the call). |
| `edit.py` | Editing messages: before approval, then after a finished round (files undone, new round). Set `OUTPOST_CHROMIUM` to a Chromium binary if Playwright's own is missing. |
| `askrestart.py` | A question an agent asked outlives a restart of the controller: the task page still shows it, the answer carries the task on, nothing is asked or paid for twice. |
| `rerun.py` | Edit the plan (before approval, via the pencil on the plan card) and re-run an approved plan. |
| `notifyact.py` | Answer the planner and approve the plan from the ntfy notification buttons: the option in Settings, the single-use pages without a sign-in at phone width, and the used link. Then: approving in Outpost ends the link, switching the option off ends every link, and no button is sent with a link address that is not https. |
| `sealedapps.py` | Settings → Integrations → Hermes and OpenClaw and their buttons in the sidebar, one after the other: the rig's own answer (not available, no system service), then with answers made up in the browser installing with progress, the switches, restart, delete and remove with their questions, going back after a failed update, the note about a model's context, an ordinary account, a phone. |
| `messaging.py` | A messaging app from end to end against a stand-in for Telegram's servers: a refused and an accepted bot token, strangers get no answer, linking with the code and the confirmation, then from the phone a task with a question, the plan's approval (once), the zip, a chat, and unlinking. |
| `discord.py` | The same for Discord, against a stand-in for its HTTP API and its gateway: connecting, linking with the code alone, a task with its plan approved from a button (each press answered within Discord's three seconds), a chat, a dropped connection that loses no message, and unlinking. |
| `secondcopy.py` | A second copy of a busy model: joins a second real node, keeps the first busy with a long answer, and checks that an API request that waits gets a copy on the empty node after 15 s, that the copy answers it, that Recent model changes says why, and that the long answer is not disturbed. No browser. |
| `worklimits.py` | How much work Outpost can take: a project of 12,000 files whose tests must run on the node, a spreadsheet of 500,000 rows, 150 files of 30 KB in one Artifacts folder (and how much is written to disk for them), and 300 tasks at once, stopped again. Light pages must stay fast all the while. `FILES`, `ROWS`, `DOCS` and `TASKS` change the sizes, and names of parts on the command line (`files sheet knowledge tasks`) run just those. No browser, about a minute. |
| `manytabs.py` | One chat, project, task and settings page open in two tabs and on a phone, with a second person and the command line client beside them, in about 2 minutes: both sides send, queue, edit, rename, delete, approve and save in the same moment, one loses its connection or an answer, sleeps, or gets answers late. Nothing may be lost, doubled, overwritten without a question or shown in one place only. `ONLY="queue delete"` runs the checks with these words in their names |
| `badmodels.py` | Badly behaved models and engines: the fake llama-server answers in 52 broken ways (endless, repeating, cut in half, empty, thinking only, broken tool calls, bad JSON and encoding, error pages, crashes, freezes). Every chat must end in time with its text or a message that says what went wrong, Stop and errors must keep what was written, a broken node must not take the calls of others, and a frozen server must be started again. Also project chats, tasks, the API routes and `outpost ask`. With names (`badmodels.py chat endless,half`) it prints the raw results instead. Starts five more nodes; no browser, about two minutes. |
| `manyusers.py` | Many accounts at once: 20 people with two browsers and an API token each, on 3 nodes, sign in together, then chat, ask over the API, upload, search, start tasks and change settings for 45 s while an admin changes nodes and accounts. Nobody may be shown another person's text, every answer must belong to its question, light pages stay fast, and one person's 12 requests at once must not go before everybody else's one. Fails on data races with a race build (`OUTPOST_E2E_RACE=1 sh testing/e2e/run.sh up`). `ACCOUNTS`, `NODES`, `SECS` and `HOG` change the size. No browser. |
| `launch.py` | `outpost launch`: the real program with an MCP only token starts a stand-in for Claude Code (`testing/fake_coding_tool.py`), which hands a request to the cluster; the chat and its answer show in the web UI. A Chat only token is refused with advice and works with `--local`; a tool that is not installed is named. |
| `clientlibs.py` | The official OpenAI, Anthropic and Ollama client libraries (Python and JavaScript, pinned versions, installed from PyPI and npm into the rig's folder) against all outside APIs: plain and streamed chats, tools and the libraries' own tool runners, pictures, structured output, embeddings, model lists, a model loaded by name, errors, time-outs, cancelling, and answers that take longer than a client waits in silence. `OUTPOST_TEST_API_SIGN` in the rig shortens the 4 minutes after which an answer starts early. Needs Node.js. No browser, about 2 minutes. |
| `routedecide.py` | Project chat routing with a stub decision model: Models marks it Routing, chat does not offer it, the node gets it by itself; a sure pick sends the message to the existing thread instead of starting a task, an unsure one leaves the chat model's task. Desktop light, phone dark. |
| `taskmenu.py dark\|light` | Sidebar task menu: right-click, the ⋯ button, Shift+F10, F2 rename, pin, copy link and prompt, duplicate, delete, and the phone drawer. Screenshots go to `run/menu/`. |
| `catchup.py` | Away from a project chat and back: the posts that came meanwhile are one "While you were away" list, folded under it and opened again, and a thread's question nobody saw goes out as a notification. |
| `pause.py` | Pause a project from its menu: work asked for waits while the chat answers, one task's Resume is refused, and Resume project starts it. |
| `askcards.py` | The project chat as coordinator, wide and on a phone: one message becomes two threads, their results come back as one grouped post, a thread's question and a task's questions and plan are answered on cards in the project chat, a decision is kept in the project's memory with a click, a question the owner answered before is answered by the project chat and can be changed, Resolve, and the way between list, thread and project chat on a phone. |
| `mobile.py` | The same pages at phone width. |
| `usability1.py` | Usability batch 1: Ask/Enter on the project composer, name-only New project dialog, Add node OS tabs; shots in `run/shots/usability1/`. |
| `usability2.py` | First-run checklist on New task (Add a node / Pick a model buttons, card gone once a node has a model); shots in `run/shots/usability2/`. |
| `backup_restore.py` | Backup and restore round trip through the API, no browser: creates a chat, project, group and memory entry, downloads a backup, restores it into an empty folder with `install controller --restore FILE --no-service`, starts a second controller on it (port 18461) and compares the ids, a chat's messages and the admin password; a wrong passphrase restores nothing. |
| `chaos.py` | Failure drills through the API, no browser: kills the fake llama-server, kills the node (and starts it again 3 s later, as systemd would), freezes the node for 45 s (no heartbeats, like a dropped network) and stops then kills the controller, each in the middle of a chat answer. Checks the answer ends with a clear error instead of hanging or keeping half an answer, the cluster recovers by itself and the next chat is answered without a long wait; about 3 minutes. Nightly only (`E2E_FULL=1`). The real-cluster version is the lab `chaos` stage. |
| `crash.py` | The short crash drill, no browser, with a controller and two nodes of its own: 40 kills at random moments and, on Linux as root or with a passwordless `sudo`, 25 power cuts, while chats, tasks, accounts, uploads and updates run; after each one everything confirmed must still be there. It runs `testing/crash_drill.py` (see *Crashes and power cuts*); about 6 minutes. Nightly only (`E2E_FULL=1`). |
| `drill.py` | The short cluster drill, no browser, with a controller and three nodes of its own: two random lists of 60 whole-cluster actions (loads, chats, tasks with models of their own, pauses, restarts, removed nodes, deleted chats and projects, controller restarts), each followed by the rules that must always hold. It runs `testing/cluster_drill.py` (see *Random cluster actions*) with seeds from the clock; about 10 minutes. Nightly only (`E2E_FULL`). |
| `update_rollback.py` | Update and rollback through the API, no browser: uploads the rig's own binary with a higher version string, updates the node, rolls it back, then updates and rolls back the controller; about 1 minute. Runs last in the standard set. |
| `upgrade_drill.py` | Upgrade and rollback drill across real releases, no browser and no rig (its own controller and node on ports 18470/18471, state in `run-drill/`): for each published release given (default 1.0.0, 1.0.19, 1.3.18, 1.5.0 and the newest), fills it with settings, a second user, an API token, a Claude key, chats, a project, group, memory and saved SSH servers and HTTP APIs where the release has them; updates controller and node to a build of this tree stamped as the next minor, rolls both back and updates again, and after each step compares settings.json, every stored hash, encrypted secret and key, the ids, chat messages, tasks with their files, sign-ins, the token, the node and the TLS fingerprint. After each restart two browsers must still be signed in and a signed-out one must not, and a new computer joins with a new code that works once; before the rollback it also gives the project a setup command, a spending cap and a Claude model of its own, makes the controller's own certificate authority and links a Telegram account (stand-in on port 18703), which must survive the rollback and work again after the next update; it ends with a stop and a kill of the controller. About 3 minutes per release; nightly in `.github/workflows/upgrade-drill.yml`. `OUTPOST_DRILL_NEW=PATH` tests a given binary. It starts the stub Claude with `MOCK_CLAUDE_OLD_CLIENTS=1`: releases up to 1.5.16 send a temperature, which the stub otherwise refuses. |
| `mixed_drill.py` | Clusters that stay on mixed versions, no browser and no rig (ports 18480 to 18519, state in `run-drill/mixed-*`): this tree's controller with nodes 0.8.8, 1.0.0, 1.3.18, the newest release and this tree, then controllers 1.0.0 and the newest release with an old and a new node. Every node loads a model, chats, runs a command with a 3 MB result and copies a model from another; load options, embeddings, ignored settings, refusals and pools across versions; then the old nodes are updated one at a time while the others answer. About 2 minutes; `upgrade_drill.py` runs it, and then `testing/bad_release.py` (see *A release that crashes*), at its end. Versions can be given as arguments; `OUTPOST_E2E_LLAMA` and `OUTPOST_E2E_MODEL` use a real llama.cpp and model. |
| `everyday.py` | Everyday jobs: search in the sidebar (dates, whole titles, Enter), the plan editor's Starts after by name, a finished task (Show changes, a file open at once), a failed one (one Try again, the reason named), Update in a node's details, a question before models in use are replaced. |
| `usability3.py` | Update everything: one primary button, per-machine buttons behind "Choose individually…", one Check button, folded uploads, badge matches the page; shots in `run/shots/usability3/`. |
| `claudekey.py` | Settings → API keys → Claude: test a key (works, refused, no credit), saving tests it, the monthly cap beside the task cap, the model list from the stub models API with a model newer than Outpost and a retiring one, and the old `#/stash` address of Artifacts |
| `usability4.py` | Monthly limit asked once on the first cloud key (Set limit / No limit); Scheduled shows the browser clock when it differs; shots in `run/shots/usability4/`. |
| `usability5.py` | Settings autosave: planner defaults, running tasks and free-disk cards have no Save button and save after a change (including reordering Auto); shots in `run/shots/usability5/`. |
| `assume.py` | Plan first with assumptions: Assumed row on the plan card, a changed chip turns the button into Re-plan, Other… takes a typed value, a clear request has no row; shots in `run/shots/assume/`. |
| `placement.py` | Ready models card on the Models page (mode, download limit and keep settings save), the node details Model control switch (Manual and back), light, dark and phone screenshots. |
| `users.py` | Users: the admin adds a user and gets a one-time link; the new user chooses a password and lands as a plain user (no Users link, 403 on admin routes); sign-in asks for a name; the link works once; disabling signs the user out; activity list; light, dark and phone screenshots. |
| `userscope.py` | Two people on one controller: projects, memory and groups stay separate (also by id: 404), admin routes answer 403 for the user, the user's Settings shows only "Mine", Nodes is read-only, no paid-models permission means a Claude task is refused; light, dark and phone screenshots. |
| `keepsel.py` | Text selected on a project page survives the page refreshes and the page catches up when the selection is cleared. |
| `idletab.py` | The changes the state stream sends add up to what `/api/state` says; a tab in the background gets the slower stream and draws nothing; back in front it shows at once what happened meanwhile. |
| `chatcmds.py` | Slash commands in the Chat box: the "/" list, filtering, Esc, Enter picks, /help card (no message sent), unknown /word sent as text. |
| `webfixes.py` | Web fixes from the line-by-line review: the "/" list a second time, a key box stays out of the Settings save bar, the leave prompt closed by its backdrop, Back then Discard draws the page in the address bar, connecting a repository in project Settings, also by Save, with a failed try said and kept. |
| `webfixes2.py` | More web fixes from the review: a chat reload keeps the model, the Ask, Task or Research choice and an open edit; two Enters send one message; Compare closed while it runs; the Settings save bar keeps a refused card and unsaved text; a connector's boxes and the image node list survive a redraw; the highlighter never changes the text; what a plain user may still use on Nodes. |
| `webfixes3.py` | Small web fixes from the review: on a phone, Back and Forward around a page picked in the drawer; the connector sign-in switch leaves nothing unsaved; a reload (Firefox) does not bring old choices back into filters and dialogs. |
| `chatcluster.py` | Cluster commands in chat: `/status`, `/task` usage, `/models` run with no model and stay as cards; the "Let chats use cluster tools" setting is on by default. |
| `staleui.py` | A page left open across an update reloads itself when the controller reports another version, but not while something is being typed, and says so in a bar; a page that came from the browser's cache does the same. Fields a browser fills again send nothing for no node. Late answers from before a sign-in neither bring the sign-in page back nor start the page over. |
| `composer.py` | Message box shortcuts in the Chat box: lists continue and end, Tab / Shift+Tab, closing code fence, wrap selection, Ctrl+B / Ctrl+I, link paste, Up arrow recall. |
| `sendkey.py` | The Chat send-key setting (Enter or Ctrl+Enter) applies to the Chat box and the project conversation box. |
| `projpane.py` | Project pane: a task opens inside the Threads pane (address, ‹ Threads, ↗ full page, the project composer kept, the wider task width) and the Context tab (instructions, a memory note added and forgotten, Stash upload and removal, folds kept after reload); on a phone a task link opens the task page. Shots in `run/shots/projpane/`. |
| `researchpane.py` | Research in a plain chat on a wide window runs in the right pane (lanes live, report, one link line in the chat, Esc and ✕ close); a narrow window keeps it inline. Shots in `run/shots/researchpane/`. |
| `chatpane.py` | A thread chosen in the Threads list opens in the pane (a frame), the project chat stays in the middle; ‹ Threads, Esc and ✕ go back, ↗ opens it in the middle, the project chat's own row stays in the middle, narrow windows use the main view. Shots in `run/shots/chatpane/`. |
| `waitmark.py` | The Threads pane marks a thread that waits on you (amber icon, "Needs you"); the list response is edited in the browser because the stub never asks a question. Light, dark and phone shots in `run/shots/waitmark/`. |
| `projthreads.py` | Project threads: a new project's first message goes to the project chat, whose answer starts a thread (`[start thread]`); the thread opens in the pane and answers there, a card sits under the answer, the list has the project chat first, ＋ New thread starts one by hand with its parent, links out of the frame go to the page; on a phone the card opens the thread. Light, dark and phone shots in `run/shots/projthreads/`. |
| `stashdrop.py` | Artifacts takes files anywhere on the page: an empty list starts a folder called Documents, an open folder gets the files, a list with folders but none open refuses with a hint. Run on a fresh rig. |
| `projdrop.py` | Dragging files onto the project's Threads panel uploads them to the project's Artifacts (the panel shows a drop hint while dragging; a drop elsewhere does nothing). Shots in `run/shots/projdrop/`. |
| `projfiles.py` | Project Artifacts as folders and files: a finished task's **Result files** and build output cards open its file browser in the pane; uploads (files through the dialog, a folder by its paths) open in their viewers (CSV table, picture, PDF text, STL 3D, audio, Markdown with Preview); a file, a folder and a build output are deleted. Shots in `run/shots/projfiles/`. |
| `panelresize.py` | Project Threads pane: Artifacts row with documents, folding groups (kept after reload), dragging the left edge (clamped, remembered, keyboard, double-click reset), the same edge on the Chat page's chats list, no edge in the narrow overlay or on a phone; `before` only takes screenshots. Shots in `run/shots/panelresize/`. |
| `pjwelcome.py` | New project welcome: greeting, three starter buttons that fill the message box and switch Ask/Task/Research, empty Threads pane line. Shots in `run/shots/pjwelcome/`. |
| `panextras.py` | Threads pane and conversation extras: search box, notices between messages (project instructions), day lines, the unread dot. Shots in `run/shots/panextras/`. |
| `projectnew.py` | Projects page: "New task in this project" in a card's menu opens that project's page in Task mode. The base branch box of the new-project dialog and the settings. |
| `bigfiles.py` | A task keeps the files it was not asked to throw away, in a project with a repository in a folder: a document too big for the node gets one sentence changed in place and is pushed, and a result that lost most of a file waits on the page until **Commit it anyway**. |
| `threadfile.py` | A thread's files and steps: a file that its task wrote opens beside the thread, is searched, copied and quoted into the message, Esc closes it first, ↑ and ↓ go through the threads, a pinned thread stays on top until it is resolved, what the owner writes in a thread shows as one line in the project chat, and narrow windows and a phone show the file over the page. |
| `taskbranches.py` | A project whose tasks each get a branch: made in the dialog from a repository in a folder, two tasks at work at the same time, each pushed to a branch of its own from the newest base branch, a follow-up on the same branch, and tasks for the same files that wait for each other, with **Start now**. |
| `gitwalk.py` | A repository project from nothing to a merged pull request, against the stand-in GitHub of the rig (`mock_github.py`, started by `run.sh`, with a `git` in front of the real one that clones `https://github.com/` from it): a wrong token explained, the token link, a token saved in the project's settings, a task that ends with a pull request, a review comment on it fixed with **Fix this** (only after an approval, quoted as somebody else's), and the project chat merging it after a yes. A second one is merged with one click on a choice, which shows what Outpost knows it does. |
| `finishpr.py` | Outpost finishing its own pull requests against the same stand-in GitHub: the switch in Project settings, a pull request that is merged by itself once its checks are green, one left to the person with its button, its own review with a fix, and the repair when the base branch turns red after the merge. About eight minutes. |
| `taskmode.py` | Chat Task mode (the old New task page): `#/new` redirects into it, options, starters, Save for later keeps the options, and the started task carries them. Run on a fresh rig. |
| `chatthink.py` | Chat thinking behind a fold (closed by default, stays open when opened, kept after reload), the green working bar, and an answer cut at the length limit carried on automatically. |
| `chatpage.py` | Chat page layout: model cards on a new chat, the docked composer, chats listed in the left sidebar (no right-hand panel) and the phone drawer. |
| `chatload.py` | Load from chat: a plain "load X on <node>" line runs as `/load`, a catalog model that downloads asks on a card, Skip loads nothing, an already loaded model needs no card (desktop light and dark, phone). |
| `addnode.py` | Nodes → Add node → Windows: the command has none of the shapes ClickFix filters such as uBlock Origin flag, Copy puts exactly it on the clipboard, Other ways has Download links with the usual file names (light, dark, phone). |
| `brand.py` | Settings → Name and color: name and accent preset apply to the sidebar, tab title and accent, survive a reload, Reset restores the defaults (light, dark, phone). |
| `setdefaults.py` | Settings marks settings changed from the default with **Changed** and **Reset** and a dot on the section link; Reset saves a self-saving switch at once and puts a Save-button field into the save bar. Also the node details' **First token** and **Prompt** rows after one chat, and the 90d range (with a simulated 90-day history for the shot). Light, dark, phone. |
| `callcapture.py` | Settings → Chat → Keep exact prompts: off by default, turning it on asks first, a chat answer shows **Exact prompt kept** and **View** opens the exact messages and reply, the list under the setting, Off removes what was kept. A plain user sees the note but gets no **View**, and the routes refuse them. Light, dark, phone. |
| `wizard.py` | Setup wizard: not opened on a controller past first run; Settings → Run setup again walks name and color (saved, previewed), models (an NFS share's command and waiting state, a mounted folder's download and library choices), first node (join command, node online), starter model rows, privacy and updates (only changes sent), summary and Finish later, then every step of Advanced setup (light, dark, phone). |
| `chatsidebar.py` | Chats in the left sidebar; a chat moves into a project and back from its ⋯ menu; two conversations in a project and switching between them; the Ask \| Task \| Research switch starts a task and its card shows under the message (light, dark, phone). |
| `opinion.py` | Second opinions: no button while the advisor is off or is the model that answered; picks the stub Claude as advisor in Settings, asks for an opinion, answers again with it, and goes back to the first version (light, dark, phone). |
| `statuspost.py` | The grouped status post in a project chat (summary line, Needs you / Done / Still working, links to each thread and task, PR chips) in light, dark and phone; the items are put into the page, the batching is covered by Go tests. Then a review request starts a real thread and "What are the threads doing?" is answered with the same list, without the model. |
| `chattask.py` | Task mode in a plain chat: no New task in the New menu, Ask \| Task switch without Research, the task line under the message, the task page's ‹ Chat link back (light desktop, dark phone); files attached in Ask go along to the task, a page added from a link is refused. |
| `embeddings.py` | `/v1/embeddings` through the real controller and a node running the stub llama-server (the model file is pushed, the embedding server starts, vectors come back unit length and similar texts are closer), base64 format, `/v1/models` listing, and the Embedding tags on the Models page (dark and phone). |
| `speech.py` | Dictation and audio files: `/api/speech/transcribe` through the real controller and a node running the stub llama-server (speech model and projector pushed, input_audio answered), bad audio refused, the microphone button with a fake microphone, in Chromium and Firefox only (record, stop, text lands at the cursor), and a 70 second audio file attached as a three-piece transcript document. Shots in `run/shots/speech/`. |
| `stash.py` | Artifacts: make a folder, drop files and paste text, search it (marked words, passage view), change passage size, search from a chat (＋ menu, chip, cited Sources, folded "Searched" line, nothing relevant), no Artifacts data on the node, a project's own folder (Artifacts button, hidden from the list, removed with the project), delete; desktop dark and light and phone. |
| `storagechats.py` | Settings → Storage: chat parts in the bar, Chats by size, clearing a chat's code files, deleting a chat; desktop dark and light and phone. |
| `chatpolish.py` | Chat export (Markdown, text, print view), the chat instructions dialog (text box only, no personas), Compare between two nodes (joins a second real node from the same binary) and the Local models tiles on the Usage page; desktop dark and light and phone. |
| `chatversions.py` | Chat edit and resend, regenerate, version arrows, branch, per-chat instructions and the Chats search box (desktop light and dark, phone). |
| `modelsampling.py` | Models page: per-model Sampler settings dialog (range check, save, pill, reset) and the Settings "Download models from" address (bad address refused, good one saved). |
| `modelcleanup.py` | Models page: the Last used column reads "now" for the loaded model, the File warning fold opens on a stub model file that is not a GGUF, Only load manually in a row's menu shows the Manual tag and Auto then says why it does not answer, and the cluster-wide Clean up… dialog says nothing is unused on a fresh rig. |
| `modelupload.py` | Models page: ＋ Add model jumps to the Add a model section and its four tabs show one way at a time; upload a GGUF in chunks (and a non-GGUF refused) and download one from a web address (loopback refused until the local-network box is ticked), and a GGUF copied into the controller's models folder is found, added and pinned. |
| `modellibrary.py` | `testing/model_library.py` on the rig: models of six kinds are downloaded into a network folder (a temp folder), checked on the node and removed from it, the node gets its own model back, a model that cannot work is recorded, and a second run does nothing. With `E2E_FULL=1` it also waits (about 6 minutes) until the helper models' copies are gone from the node. |
| `modelshare.py` | Settings → Models → Model folders on the network: a temp folder stands in for a mounted share; a relative path is refused, the folder is read, a model found there is added to the library without being copied, and Add new models adds the other one by itself. |
| `chatqueue.py` | Queue a message while an answer streams: Send becomes Queue, one message waits with a cancel, it goes out when the answer ends, a second is refused (light, dark, phone). |
| `projresearch.py` | Project research: with chat web search on, the node planner looks an unknown name up ("Searched the web" chip), starts research, lanes run live with Stop, the report lands in the conversation and in the project's Stash, the Stash link opens it (light, dark, phone). |
| `projectreads.py` | Project conversation reads files: chips for list, search and read calls, `path:line` links opening the read-only file viewer (light and dark). |
| `toolscript.py` | Scripts that call several tools: in a project conversation the fake model sends one `tool_script` call that searches and reads a file; the answer carries what the script printed, and the details list each tool the script used and "Ran a script". Loads the rig model with an 8,192-token context for the run and puts 4,096 back. |
| `preview.py` | Live preview: HTML and Mermaid answers become cards; the sandboxed panel runs scripts with network and cookies blocked, Code tab, versions, Save to project, dark and phone. |
| `recall.py` | Looking up past chats and memory: the switch in Settings → Memory starts off and is saved; a chat that refers to earlier work searches, opens the past chat (chip links to it) and reads memory; nothing is looked up when off (light, dark, phone). |
| `importapps.py` | Import from other apps: made-up Claude, ChatGPT and coding tool exports, the review (filter, too long, project facts), importing, importing again, setting up a connector, removing the chats (light, dark, phone). |
| `memory.py` | Memory: add a fact in Settings, take a suggestion under a chat answer with Edit first, edit and list (light, dark, phone). |
| `docs.py` | Documents in chat: a PDF and an XLSX through 📎 (composer chips, the model gets the text, message chips with pages, sheets and words, the Text link) and a scanned PDF's warning (light, dark, phone). |
| `newuser.py` | What a first-time user ran into: empty boxes say what is missing, a chat with nothing to answer it says why (no node, still downloading, no model) and who can fix it, people who are not admins get no admin steps, and Check cluster hides link tests with one node. |
| `ownnet.py` | Phoning home: the Off / On / Per chat setting under Settings, Security is saved, and the **Internet for code** switch in a chat's ＋ menu exists only under Per chat with Run code on, starts off and shows as a chip while on (light, dark, phone). |
| `runcode.py` | Run code in chat: turn it on for a new chat, the model's first Python program fails and the fixed one runs on the node for real; run cards (code, output, SVG chart, CSV download), an edited file that lost a row or kept its old total says so, toggle remembered (light, dark, phone). |
| `research.py` | Research mode: pick Research, lanes (waiting, working, done) against a DuckDuckGo stand-in in `mock_claude.py`, report with numbered sources, lane record and Open report panel, Stop marks lanes stopped (light, dark, phone). |
| `cad.py` | New 3D model page: a scripted model writes OpenSCAD (a typo first, fixed in round 2), the node renders it with the real OpenSCAD (needs `openscad` on PATH), the viewer draws it, a parameter re-renders and "Ask for changes" edits it. |
| `chat3d.py` | Chat to 3D: a clear 3D request opens the 3D card on Send (mesh note, look-up boxes), Answer in chat instead (and the chat stays in chat), a 3D-printing question answered in chat with Make this in 3D, C++ STL text never routed, and Make it with the measurement look-up shown on the 3D page (needs `openscad`; without it, shoots the Install OpenSCAD card). |
| `nodetools.py` | Nodes page notices "No node has Chromium/OpenSCAD": recommended node, Install posts the right request, Not now hides it. State is patched in the browser; nothing is downloaded. |
| `advisor.py` | Hardware advisor card on the Models page ("What would unlock more"): closed by default, opens, lists bigger models with an estimate note. Shots in `run/shots/advisor/`. |
| `projdraft.py` | "Draft from the files" in a project's settings: with no files it says so; with a README and go.mod the stub planner's draft is added under the rules already typed, and nothing is stored until Save. |
| `prreview.py` | Review a pull request from a GitHub project's menu: draft appears, can be edited, Post asks first and sends the edited text (the project's git address and the API calls are patched in the browser; light, dark, phone). |
| `tryout.py` | Try a model on my chats (Models page): replays the last question of a recent chat on the loaded model and shows the old and new answers side by side with speeds (light, dark, phone). |
| `tightfit.py` | Tight fits at 1280 px and on a phone, with 25 simulated nodes: the update chip stays whole beside a long node name, the Models library keeps its row buttons in view, the Usage cards form rows of three, palette rows are the same height, a task's name keeps room in the pane beside its chat, and on a phone the Nodes heading buttons and an answer's actions stay on one line and the node details badges stay clear of the arrows, Recent jobs in the details fits, a long message is not squeezed and settings labels flow as one text. Tick boxes take the chosen color. |
| `energy.py` | Electricity estimate card on the Spending page (kWh, nodes, nodes without a sensor, price saved); the response is patched in the browser (light, dark, phone). |
| `gpucheck.py` | GPU speed check line in a node's details (slower, faster, skipped) and the Re-check request. The node's GPU and check result are patched in the browser. |
| `chatimages.py` | Chat screenshots: `novision` checks the warning and refusal with the text-only rig model; `vision` (after adding `mmproj-F16.gguf` to `run/ctl/models/tiny-test/model.json` `hf_files` and restarting the controller) sends a pasted image and checks the thumbnail and that the fake server got it. |
| `chatpaste.py` | Long paste in the Chat composer becomes a text chip (typed text stays), the edit dialog saves and removes, Ctrl+Z puts the text back inline. |
| `groups.py` | Sidebar groups: the single grouped list (status icons, status order), new group, dragging a task and a chat onto a group, Move to group, rename, colour, move, delete, and the phone sheet. Runs first: it expects a controller with no groups yet. |
| `reposkills.py` | Skills in a project's files: unused until the owner reads and approves them in Project settings, a change (with an invisible character in it) shows as a diff and asks again, and an API token cannot approve; light, dark and phone. |
| `schedchat.py` | A schedule asked for in a project chat: the card saves nothing until **Save schedule**, then the saved task is on the Scheduled page; light, dark and phone. |
| `schedules.py` | Schedule dialog (every few hours, chosen days and refusing none, monthly on the 31st, the preview line) and the Scheduled page: sidebar count, Run now history, open row, Pause/Resume, Pause all banner, ⋯ menu (Edit request, Duplicate, Remove schedule, Escape), phone layout. |
| `triggers.py` | Event triggers on saved tasks: the Start when section of Edit saved task (add, change the event, remove, save, a bad name pattern refused), the On event label and grouping on the Scheduled page, a real run started by uploads to a project's Artifacts (pattern match, two uploads combined into one run after the 30 s debounce), phone width. About a minute. |
| `settingssearch.py` | Settings search: "api token" finds Security › API tokens first, no-match line, folded help opens on a match, Esc restores the open section, "/" focuses the box, Connect a tool tab opens for "ollama", the API keys pointer link, phone width. |
| `refusedsave.py` | Controls that save at once go back to the saved value when the controller refuses: Settings boxes (memory, local-only, wake, cards that save themselves) while typed text waiting in the save bar stays, a chat answer's Try on menu; the phone Settings search icon is inside its box. |
| `inputmethod.py` | Typing Japanese or Chinese: the Enter that ends a word sends, saves and renames nothing, and a chat or list drawn again meanwhile leaves the word alone. Chromium types through its real input method interface, Firefox and WebKit get the events in the order each sends them |
| `read_shared.py` | What every page shares: signing out and in as another person, the same person keeping open dialogs, a failed Sign out, the live updates coming back after an outage (through a TCP proxy), renaming on a phone, long drafts, invite links, the palette for plain users, phone layout of Schedule, Scheduled and Users |
| `read_settings.py` | Settings, Usage, Skills and the setup wizard: amounts that cannot be read are refused, the save bar follows what is really saved, typed text is not wiped, uploading a new skill version, late answers, skipped wizard steps |
| `read_project.py` | Project pages, files and memory: Back and Forward with threads in the pane, cancelled settings, drafts and late answers for another project, failed uploads, files opened twice, what a Can use member is offered |
| `read_tasks.py` | Task page, saved tasks and groups: a file edit stays with its task and asks before it is lost, typed caps and answers, text and pictures added while a message is on its way, the schedule's saved time, late answers |
| `read_artifacts.py` | Artifacts, attachments, previews, Markdown and connectors: tabs in copied code, one upload per drop, leaving during an upload, messages sent while a file is read, searches that overtake each other, slow Markdown input |
| `read_chat.py` | Chat page: files, skills, cards, queued messages and dictation stay with their chat, a chat keeps its node while that is offline, refused buttons, export of stopped answers, slash commands in a new chat |
| `read_nodes.py` | Nodes, Models, New image and New 3D model: choices kept over a redraw, late answers for another node or model, a cut-off update, Ready models saved one after another, tune runs found again, a playing video |
| `fable_web.py` | Web page faults found by the whole-repo read of 2026-12-29: blocked tab storage, Esc beside an open file, the help card's mode row, the Send button after a mode change, a redraw held back during an answer, Edit and resend for a started message, Copy of a link code, one link test at a time, one join code from the setup wizard |
| `read_totals.py` | Lists the controller cuts off say how many there are; a node's own older jobs, times across a summer time change, no Regenerate on a research report, a failed answer keeps its text |
| `again_page.py` | The sidebar, pushed lists and notes: the focus stays in the box that was clicked after a rename, a late answer does not undo a pushed list, a refused Dismiss is said, "Local only" shows at once, pasted text is not lost to the reload after an update |
| `again_chat.py` | Chat page, message box, dictation, Compare and preview: edits kept over another page and a reload, commands and Branch answered after another chat was opened, attachments of a queued message, choices made while a chat loads |
| `again_art.py` | Artifacts, files, images, 3D, memory, skills and attachments: late answers for another folder, double presses, typed values kept over a redraw, damaged STL files, what a plain user is offered |
| `again_project.py` | Project pages, groups and Try a model: late answers after another project was opened, settings and new-project text kept, limits said instead of cut off, a thread in the pane that starts a task or moves |
| `again_tasks.py` | Task page, saved tasks and dialogs: files read again before an edit, picked answers, caps and plan edits kept over a redraw, double presses, dialogs opened for the next item while the first still saves |
| `again_nodes.py` | Nodes page and its dialogs: Load, Hours and Clean up answered late, helpers and settings kept, numbers that cannot be read, a node with its own model server, IPv6 addresses, a full disk, keyboard steps through nodes |
| `again_models.py` | Models, Usage, updates and the setup wizard: typed caps kept, late answers for another repo or address, refused uploads named at the end, a cancelled update with clocks apart, wizard text kept over Back, Next and Skip |
| `again_settings.py` | Settings, users, connectors, SSH servers, web APIs and programs: text typed while something else saves, Discard on leaving, no false questions about unsaved changes, buttons that work again after an outage, double presses |
| `trustcert.py` | A certificate other apps trust: an administrator makes the controller's own certificate authority in Settings, the node stays connected through the swap, Python with only the downloaded `outpost-ca.crt` accepts the controller and refuses another name, a name outside the authority's limits is refused, and issuing again keeps the first download right. Leaves the rig on the issued certificate. Screenshots in `shots/trustcert/` |
| `again_rest.py` | What a check of those fixes found beside them: questions about names that are questions themselves, a storage limit typed with a thousands comma |
| `subtaskrows.py` | A task's subtask list at 1280, 900 and 390 px: a long note (a best-of judge's reason, a long error) never covers or squeezes out the subtask's name. Made-up subtasks, changes nothing. Screenshots in `shots/subtaskrows/` |
| `typedtext.py` | Typed messages and plan wording: `code`, **bold**, lists and fenced code are formatted, anything else (comments, `__init__`, diffs, an open fence) stays as typed. Changes nothing. Screenshot in `shots/typedtext/` |
| `errorwords.py` | What the web UI says when a request fails: no answer, a 502 from a proxy, an empty 500, a 413, the controller's own words, a missing chat, an ended sign-in; a pop-up starts with a capital and stays long enough to read |
| `phonefit.py` | Phone width with 14 simulated nodes: node details (Pause menu clear of its label, GPU line on one line, model name not squeezed by its buttons) and a new chat's Task mode (a long project name stays inside the chat box, the model box keeps a usable width, Start task stays at the right); no Settings section is wider than the screen, nor is Models with a pick recommended for several long-named nodes. |
| `a11y.py` | Accessibility: every page, settings section and main dialog in light and dark: controls have names, nothing works by mouse only, text contrast, one main area and heading; then by keyboard: the skip link, tabs, menus, dialogs giving the focus back, the focus and clicks surviving a redraw, the closed phone drawer staying out of the way, and what is announced to a screen reader. Tests rules a script can check, not a real screen reader. |
| `phonesweep.py` | Phone sweep at 390 and 430 px, light and dark: 14 pages and the main menus and dialogs (answer menu, chat menu, + menu, New menu, Add node, node details, New project, project threads and menu) with no sideways scroll, nothing past the screen's edge, Esc closing each one and the drawer, a streamed chat answer, no page errors. `SHOTS=<dir>` saves screenshots; run it with `OUTPOST_E2E_BROWSER=webkit` for iPhone Safari's engine. |
| `updchannel.py` | Update channel box: the pick stays while the confirm question is open and the page redraws, after the save, and when the branch list is read again with a stale answer; Cancel goes back to the saved channel. The branch list and the save are answered by the script. |
| `updinterval.py` | Update-check interval: Settings has no box for it; a value set through the API (24 hours) survives saving the Updates card, the Nodes page update details say "Checks every 24 hours", out-of-range values get 400, and it ends back on the 6-hour default. |
| `pickbestall.py` | Nodes › Pick best for all: the preview lists the node's model, what it replaces and the download; the confirm sends exactly the previewed picks (answered in the browser, so nothing downloads); a paused node is listed under "left alone" and the button is off. |
| `taskrewind.py` | Rewind a finished task's files: a task, a hand edit, a follow-up and another hand edit, then the Changes dialog of the hand edit: "Rewind files only" restores the file and leaves the thread, "Rewind to after this request" restores it and dims the later requests. About two task runs. |
| `connectors.py` | Connectors: add an outside MCP server (a stub in the script) in Settings → API keys, tools listed, the header value never shown, a per-tool policy saves, the chat ＋ menu switches it on with a chip and off again; light, dark, phone. |
| `mcpprogram.py` | A program as a connector: off until the switch is on; the page for a cluster where no node can; refused text; the button for a missing tool; the review page (versions, node picker, sites, hidden secrets), install of a stub package that runs in a real sealed space, a blocked site, editing sites, a site in the own network (confirmed), replacing a secret, update, Stop now, switching off, Remove. On a machine that cannot seal off a program it checks the first part and says so. |
| `connoauth.py` | OAuth sign-in for connectors: off until the switch on the Connectors card is ticked (no button, start and the return address refuse); then Sign in with OAuth against a stub MCP server with its own sign-in service (discovery, registration, PKCE checked by the stub), back to Settings signed in, tokens never in the page or the API, a used state refused, an access token that ran out renewed (twice, with one-use refresh tokens), a sign-in the service ended, a declined sign-in, Sign out. |
| `sshservers.py` | SSH servers: add one in Settings → API keys (a pretend SSH server from `testing/e2e/sshstub` runs beside the script, so it needs `go`), the host key starts untrusted and nothing runs until it is trusted, Test connection, the private key never on the page, then a typed `/ssh` in a chat shows what the server printed; light, dark, phone. |
| `bgskills.py` | Background skills: Settings → Tasks lists all 12, turning one off, editing the house style and Reset save through the API; Settings → Memory marks a `Style:` note as house style and shows the cluster's house style; light, dark, phone. |
| `httpapis.py` | HTTP APIs: add a Proxmox-style API in Settings → API keys against a small HTTPS stub with a self-signed certificate (needs `openssl`); the certificate starts untrusted and nothing is sent until it is trusted, Test connection reaches the stub with the token, the token never on the page; light, dark, phone. |
| `labsuite.py` | The lab `features` stage (all three tiers) against the rig, then checks it left no `lab-test-` chats, projects, saved tasks, groups or memory behind and that the test user is disabled. |
| `attack.py` | The lab `attack` stage (`testing/lab_attack.py`) against the rig, no browser: every `/api/` route with no, made-up, limited, plain-account and switched-off credentials; marker words in other people's private items that the attacker must never see; copied cookies after sign-out, password change and reset; writes from another origin; a rogue node's forged job reports and oversized messages. Then checks both test accounts are switched off and the rogue node is gone. |
| `inject.py` | Planted instructions, no browser: the stand-in model obeys every `DRILL>> tool {json}` line it sees. A line in an uploaded file that opens a web address with a private word in it is refused; a line in a web search result that starts a task shows its card although Always allow is on, and "no" starts nothing; the same line typed by the person runs with no card. The full table of sources and ways out is `cmd/outpost/inject_drill_test.go`. |
| `labbench.py` | The lab `benchmark` stage against the rig (no browser, about 2.5 minutes): the first run writes one valid result without the node's name and puts the model back with its settings; against a much faster history it measures twice, names what is slower and fails; an unknown node fails. |
| `tokenusage.py` | Usage page, By API token: calls through two tokens are counted with the same numbers the API answered, a revoked token keeps its row, an unused one has none, and the table fits a phone. |
| `tokenscope.py` | Settings, Security: API token access is one choice (Chat only by default), each choice stores the right scope, Full access is stored as an empty scope like older tokens and is labelled "full access" in the list; light, dark and phone shots. Removes its tokens after. |
| `chatmd.py` | Chat answers drawn as markdown (headings, lists, table, code with Copy, links); HTML in an answer stays text. Screenshots before and after. |
| `chatpicker.py` | The chat model picker with many simulated nodes: one card per model, "Pick a specific model…", a chat sent to "this model, any free node". |
| `fileview.py` | File viewer: picture thumbnails and `data-view` links open over the page (pictures, CSV table, JSON laid out, text with line numbers, 2 MB cut), ← / → / Esc, backdrop click, a PDF still downloads, Ctrl-click still opens a tab; light, dark and phone shots in `shots/fileview/`. |
| `chatreact.py` | Reactions on answers: react, note a bad one, clear it; the next answer is told. |
| `chatskills.py` | Chat skills: slim sidebar, the ＋ menu, skill chip, suggestion and confirm card, the Run code switch. |
| `dropzone.py` | Drag and drop of release binaries onto the update bar's Details panel. |
| `skills.py` | Skills page: the two built-in skills, Files tab preview and code, a skill written by hand with versions and restore, Duplicate of a built-in, turning one off, the chat's ＋ menu and `/` list, a skill picked for one message, Delete; light, dark and phone width (set `SKILLS_OUT` for screenshots). |
| `nodebulk.py` | Nodes page tick boxes and bulk bar: ticking a box does not open the details panel, Pause and Resume on the real rig node, History in the details; 12 simulated nodes in light, dark and phone width (set `NODEBULK_OUT` for screenshots). |
| `nodesettings.py` | Node details panel and All settings window: quick settings, Changed from the defaults with Reset, the window's address, search, Changed switch, Esc, Allow commands from the window and the `?focus=exec` link on the real rig node; the Settings table, its `#/nodes?view=settings&focus=exec` address and Set… with Reset for ticked nodes; 12 simulated nodes in dark, light and phone width (set `NODESET_OUT` for screenshots). |
| `laptop.py` | Laptops on battery: on the real rig node, with `run/power.json` standing in for the battery, unplugging pauses it, *Work anyway* lets it work, plugging in ends both, and *Pauses on battery* turns it off; 12 simulated nodes (on battery, told to work, too hot, a game running) in light, dark and phone width (set `LAPTOP_OUT` for screenshots). About a minute and a half. |
| `manynodes.py` | Not a test: helper that the "many nodes" scripts import to simulate N nodes in the browser. |
| `rigreset.py` | Not a test: `run_all.sh` calls it to save the rig's settings at the start and put them back after a failed script, so one failure does not cause others. |
| `pwlaunch.py` | Not a test: helper every script launches its browser through; `OUTPOST_E2E_BROWSER` picks Chromium (default), Firefox or WebKit (see below). |
| `whofixed.py` | Not a test: checks that a finished task's tests were fixed by the right one, a node after a paid plan (`edit.py`, `taskrewind.py`) or Claude when it was picked for the whole task (`flow.py`). |
| `bigpool.py` | How many nodes one pool holds, with real llama.cpp programs and a small real model: loads it over each number of helpers in `HELPERS` (default 1, 4, 8, 15 and 16, all on this machine), chats, and expects 16 to be refused. Start the rig with `OUTPOST_E2E_LLAMA=<folder with llama-server and ggml-rpc-server> OUTPOST_E2E_MODEL=<file.gguf>`. The nightly run does it with two helpers through `realpool.sh`, which downloads the newest llama.cpp and a 105 MB model first (Linux x64; `REALPOOL_LLAMA` and `REALPOOL_MODEL` name your own). |
| `manyperf.py` | Redraw time of the Nodes and Models pages with 1, 50, 100, 200 and 1,000 simulated nodes (`SIZES`, `RUNS`); fails when a page's p95 redraw passes 250 ms at 100 nodes, or when a long list draws every node at once or **Show 100 more** and **Select all** miscount. The controller side is `sh testing/run_all.sh perf`. |
| `safariphone.py` | What a walk in Safari's engine and on a phone found: a page opened by a link starts at its top and Back returns to your place, short pages do not scroll on a phone, dropdowns draw their own arrow, words in tables stay whole, a pinch does not shrink the chat, an iPhone does not zoom in on a field. |
| `languages.py` | People's text in every language, on a desktop and a phone: a user name of 30 Arabic letters, Arabic and Hebrew titles that show their beginning, sentences, lists and tables that run from the right, a very long project name, searches for Chinese, Thai and French words, a Russian file in an old encoding, names of downloads. |
| `yearsdata.py` | 3,000 tasks, 400 chats and a chat of 3,000 messages, made up in the browser: the sidebar and the chat draw their first rows, **Show more** and **Show earlier messages** add the rest, what waits on you is never left out, a quote opens the old message it quotes; fails when a redraw passes 250 ms. |
| `slowdevice.py` | The web UI on a slow laptop and a slow phone: Chromium's processor slowed down 4 times (`RATE`), 14 nodes, 500 tasks, 400 chats and a chat of 400 messages made up in the browser (`slowbed.js`). Counts how often the page is laid out when a page is opened, a key is typed and an answer is written, how many messages are drawn again when one is sent, what a first load downloads, and what a page left open for an hour (`HOURS`) keeps; fails when one goes over its limit. `SIZES=phone` runs one size. Left out in Firefox and Safari's engine, which cannot count these. |
| `nodesscale.py` | Nodes page with many simulated nodes: filter bar, summary strip, update chips, compact rows, details panel. |
| `browserpass.py` | Browser pass: every page and every Settings section in dark, light and phone width; reports script errors, console errors and sideways overflow, and saves screenshots (`BROWSERPASS_OUT`). |
| `browserpass_new.py` | Browser pass, newer features with state edited in the browser: first-task load progress, sleeping nodes, llama.cpp line, Web search card, MoE load option, plan cards, the folded answer and a queued message kept over a reload. |
| `projectshare.py` | Project sharing between two people: the Share dialog, roles, own project conversation, losing access when unshared. |
| `projmenu.py` | The project menu: right click, ⋯ buttons, keyboard, Edit, Pin, copy link, delete, long press on a phone. |
| `projsettings.py` | Project settings: one section at a time with Save in view, the unsaved dot, replacing and removing a saved token, "Review a pull request" from the menu; light, dark, phone, with screenshots. |
| `scalepages.py` | The update table and Models page with many simulated nodes: grouped rows, holders list, summarised fit badges. |
| `settingsphone.py` | Settings shows one section at a time; the phone task header folds Files, Activity and Delete into ⋯. Needs a task (run `flow.py` first). |
| `userprefs.py` | Per-person defaults under Settings, Mine: own planner and instructions, empty goes back to the cluster value. |
| `shots.py` | Retakes the eight README screenshots (dark, 1280x800 at 2.5x, 3200x2000 files) on a fresh rig; pass `docs/images` to overwrite them, otherwise they go to `$OUTPOST_E2E_DIR/shots/readme/`. A helper, not a test. |
| `robot.py` | A robot that uses the web UI at random for 4 minutes, as an admin and a plain user on computer and phone sizes, on a controller of its own filled with months of data (see *A robot in the web UI*). Nightly only (`E2E_FULL=1`), a new seed each night. |
| `plannerpick.py` | The model picker of the message box: keyboard, Claude for just the plan with a node taking over at the approval, **Plan again with…** and **after the plan** on the plan card, Claude for one message in a project's chat, and the sheet on a phone. |
| `notices.py` | Notices around a chat: banners (safe mode, a damaged file, a full disk) leave the message box on the screen on a desktop and a phone, the line that says a project's Artifacts were not sent to a paid model, and the width of the mount-a-share form on a phone. |
| `robotfinds.py` | One check for each fault the robot found on 2026-12-24: greyed-out controls and the keyboard, what a plain user is offered, Back with a dialog open, a task's bar in a narrow pane, a file whose indexing has just begun. |
| `move.py` | The move drill, no browser: a controller with three nodes and a memory pool is restored from a backup, copied, put on another address, taken back to an older backup and started twice, and its certificate is replaced and left to expire. It runs `testing/move_drill.py` (see *Moving the controller*); about 6 minutes, Linux. Nightly only (`E2E_FULL=1`). |
| `damage.py` | The short damage drill, no browser: every state file of a controller and every file of a node is damaged in turn, and damaged backups are restored onto fresh folders. It runs `testing/damage_drill.py` (see *Damaged data*); about 3 minutes, Linux. Nightly only (`E2E_FULL=1`). |
| `leaks.py` | Secrets do not leak, no browser: puts a made-up secret into every place that takes one (passwords, API tokens, join codes, cloud keys, connector, SSH, HTTP API and git logins, the backup passphrase, secrets typed into a chat, a task and a command, and the environment of the controller and the node), uses them against stand-in services that answer with an error repeating everything they were sent (the rig's controller is restarted with its Claude, OpenRouter, Hugging Face and GitHub addresses pointing at the stand-in; the Brave Search key is only stored), and then looks for each one in every file, both logs, the backup, the support bundle, the settings export, the audit log, every list the app serves (to an admin, another account, a Chat only token and nobody), the command lines and environments of every process, what a command on the node can read, the node's memory and what the models were sent. A secret may be seen only where the script's `ALLOWED` list says so, with the reason, and each secret must have been seen where it is used, or the script fails. Restarts the controller and the node twice; about 4 minutes, Linux. Nightly only (`E2E_FULL=1`). |
| `gone.py` | Deleted means gone, no browser, about 3 minutes: puts a marker text into every place a person can put data (chats with pictures, documents, edits and instructions, memory, Artifacts, skills, a project with uploads, files, a git token and tasks, saved tasks, groups, an SSH server, an HTTP API, a connector, keys in Settings, a spoken clip, a 3D model when `openscad` is installed, and a second account with all of that), uses it, checks the node after a finished, failed, timed-out and cancelled command and after the node was killed in the middle of one, deletes everything each way the app offers (also a project with Keep in archive, and the account itself), then reads every file of the controller and the node (also inside gzip and zip data, as base64 and UTF-16, and the temporary folders) and everything the app still serves, before and after a controller restart. Fails when a marker is left that is not in its short `KEEPS` list (the audit log's names, an archive the person asked for), when a secret is readable on disk at any time, or when a share link of a deleted task still answers. |
| `soak.py` | No browser. Runs `SOAK_TASKS` tasks (default 8) through the API and, at random (`SOAK_SEED`), kills and restarts the node, the controller or both mid-task; every task must end `done`. Presses Resume for Claude tasks after a controller restart. Runs nightly in `.github/workflows/soak.yml`. |

Agent mode: the stub Claude answers requests that carry `tools` with a scripted fix (list, read,
write, run the tests, summary), and `fake_llama_server.py` answers them with streamed tool calls
(search, ask_user, report). A prompt containing "dig first" makes the stub plan an `investigate`
subtask; answer its question with `POST /api/tasks/<id>/agent-answer`. `run.sh up` repacks the
stub llama.cpp archive from `fake_llama_server.py` each time.

The fake model writes a deliberate bug in `wordcount/core.py` so the review and test-fix loop
has something to fix. `mock_claude.py` returns questions when the prompt contains "ask me
first", a one-subtask plan for follow-ups, and a fixed 3-subtask plan otherwise.

Playwright and Chromium are expected to be installed (`pip install playwright && playwright install chromium`).

Every script runs in Firefox or WebKit too: set `OUTPOST_E2E_BROWSER=firefox` (or `webkit`) and install that engine
(`playwright install firefox`). `testing/e2e/pwlaunch.py` picks the engine, drops the Chromium-only launch flags, and has
small helpers for what differs (`grant_clipboard`, `permissions`, `console_noise`); a script that needs a Chromium-only
feature (a CDP session) checks `BROWSER` and skips that part. New scripts should launch with `launch(p, ...)` from it.
The nightly E2E workflow runs the full set in Firefox and WebKit on `dev` as well as in Chromium on `dev` and `main`.
Playwright's WebKit on Linux is Safari's engine, not Safari: it has no fake microphone and speaks only HTTP/1.1, so many
open tabs of one browser run out of connections there. A run for
another engine leaves out the scripts that open no browser (`soak.py`, `backup_restore.py`, `update_rollback.py`, `chaos.py`, `crash.py`, `damage.py`, `move.py`, `leaks.py`, `gone.py`,
`labsuite.py`, `labbench.py`, `manynodes.py`): the Chromium run of the same branch already covers them. The same workflow runs
the perf and fuzz steps in jobs of their own. After every script `rigreset.py` puts changed settings back, so a script must not
rely on a setting, model copy or chat that an earlier one left.

## A robot in the web UI

`testing/e2e/robot.py` clicks, types, drags, resizes, scrolls, goes back and forward, reloads and changes pages at random,
with four people at once (admin and plain user, computer and phone) while other work goes on in the cluster. After each
step it looks for script errors, answers of 500, things a plain user is offered but refused, requests for `null`, blank
and frozen pages, dialogs that do not close, lost typing, controls that stay greyed out, "undefined" or "NaN" on the page,
typed HTML that runs, and pages wider than the screen. It needs the rig's program (`run.sh up`) and Go (to make the data), and
uses its own controller, node, ports (19500 to 19599) and folder.

```sh
export OUTPOST_E2E_DIR=$PWD/testing/e2e/run
python3 testing/e2e/robot.py                                        # the nightly run: 4 minutes, today's date as the seed
python3 testing/e2e/robot.py --minutes 15 --rounds 8 --seed 100     # two hours, seeds 100 to 107, fresh data each round
python3 testing/e2e/robot.py --minutes 30 --no-reload               # never reloads and prints the page's memory each minute
python3 testing/e2e/robot.py --replay FILE --only admin-phone       # the steps of an earlier run again, from its steps-admin-phone.jsonl
```

`--port 19600` runs a second one beside it, and `--base FOLDER` keeps the made-up data between runs. A finding is printed with
its seed, walker and last steps; the picture, all steps and the logs are in `$OUTPOST_E2E_DIR/robot/`. The seed fixes the
choices, but what is on the page also depends on timing, so use `--replay` to see a fault again. What the robot may not do for real
(change the password, remove a node, update) is the `BLOCKED` list at its top; a finding that is right as it is goes in `FINE`.

## Screenshots (visual.go)
`TestRenderShotsWithBrowser` and `TestVisualCheckFixesWhatItSees` run a fake node over a real
WebSocket that executes the Chromium job locally. They use a headless Chromium found under
`/opt/pw-browsers` or `OUTPOST_TEST_CHROME=/path/to/chrome-headless-shell`, and skip without one.

## A full disk
`testing/disk_full.py` (by hand, Linux, as root) starts a controller of its own on a 48 MB tmpfs, fills the disk and checks
that it goes on answering, refuses or keeps what it cannot save, and has lost nothing after space is freed and it is killed;
about 10 seconds: `go build -o /tmp/outpost ./cmd/outpost && sudo python3 testing/disk_full.py /tmp/outpost`.

## Damaged data
`testing/damage_drill.py` (by hand, Linux; as root it also tries files that cannot be read) fills a controller and a node with one
of everything, stops them, and then damages one file at a time in a copy: emptied, cut in half, zeroed, one bad block, missing,
unreadable, and the same to its second copy (`+bak`). After each it starts Outpost and compares. A trial fails when it does not start,
when anything is missing that the file did not hold, when a loss is not in the notice at the top of the web UI, or when the
damaged file is gone after the next save. `go build -tags e2e -o /tmp/outpost ./cmd/outpost`, then:

- `python3 testing/damage_drill.py /tmp/outpost` every file of the controller (about 2 minutes)
- `... --node` the files of a node; `... --backup` whole, cut-off and damaged backups; `... --flips 400` single flipped bits
- `--folder DIR` keeps the filled folder for the next run, `--files chats` takes only some files, `--seed N --keep` repeats a trial and keeps it

## Moving the controller
`testing/move_drill.py` (by hand, Linux, about 6 minutes) fills a controller with accounts, a chat, a project, three nodes and a
memory pool, makes a backup and keeps the folders. Each case starts from a copy: the backup restored, the folder copied, another
address and port, another machine, a backup older than what the nodes have seen, the old controller started again beside the
moved one, a certificate replaced with a node offline, a certificate that expires, join codes over a restart. It checks that
every node comes back as itself with its settings and pool, that a chat is answered, and that the web UI says what cannot come
back by itself. `go build -tags e2e -o /tmp/outpost ./cmd/outpost && python3 testing/move_drill.py /tmp/outpost`;
`--only address` runs the cases with that in their name, `--keep` keeps folders and logs, `--other BINARY --runner
qemu-aarch64-static` also starts the copied folder under a controller built for another processor.

## A bad network
`testing/badnet_drill.py` (by hand, Linux, as root, about 2 minutes) runs a controller and seven nodes in network namespaces joined by
`testing/badnet`, a small switch that makes links slow, far away, lossy or cut (it needs no `tc netem`). It checks that commands,
results, model copies and a big file come through: `go build -tags e2e -o /tmp/outpost ./cmd/outpost && go build -o /tmp/badnet
./testing/badnet && sudo python3 testing/badnet_drill.py /tmp/outpost /tmp/badnet`.

## A very small machine
`testing/small_machine.py` (by hand, Linux, as root, about 5 seconds) runs a controller in a control group with 64 MB of memory and does
what costs memory: page loads, chats, five uploads of an Outpost program, a backup. The kernel must not end it.
`go build -o /tmp/outpost ./cmd/outpost && sudo python3 testing/small_machine.py /tmp/outpost`; it also takes a size in MB and a
data folder made with `OUTPOST_YEARS_DIR` (`OUTPOST_YEARS_PART=5` makes a fifth, about one year).

## Random orders of what happens to a pool
`TestPoolOrders` (`cmd/outpost/pool_orders_test.go`) plays random orders of loads, unloads, restarts, dropped connections, firewalls and
controller restarts against a controller with five stand-in nodes and checks the rules of [docs/pool-rules.md](../docs/pool-rules.md) at every
rest. Every `go test` runs 15 orders (about a minute); `OUTPOST_POOL_ORDERS=500 go test ./cmd/outpost -run TestPoolOrders -timeout 60m` runs more, and
`OUTPOST_POOL_SEED=<seed>` repeats the one a failure names. Run a few hundred after changing pool code.

## Crashes and power cuts
`testing/crash_drill.py` starts a controller and two nodes of its own, keeps them busy, kills one or all of them at random moments
(half of them right after an answer that confirmed something), starts them again and compares everything with a ledger of what was confirmed.
`--power` puts the data on small ext4 images and shuts the file system down without writing its journal, so whatever was not flushed is
gone, as after a power cut (Linux, as root). It does not imitate a disk that lies about flushing, half-written sectors, or NTFS and APFS. A thousand crashes take about 40 minutes:
`go build -tags e2e -o /tmp/outpost ./cmd/outpost && python3 testing/crash_drill.py /tmp/outpost --crashes 1000`. It prints its seed;
`--seed` repeats the same order of crashes (the timing still differs a little). Run it after changing how something is saved.

## A release that crashes
`testing/bad_release.py` (by hand, linux/amd64, about 4 minutes; also at the end of the nightly `upgrade_drill.py`) publishes a release that
crashes on a stand-in GitHub while automatic install is on, and something that restarts programs as systemd does. Three clusters run side by
side: the controller crashes at once, it crashes after 30 seconds, or the node crashes. Each must go back by itself, hold that release, not
install it again (also not after a restart), stay out of safe mode, lose nothing, and install the next good release by itself. Run it after
changing updates, the trial of a new version or safe mode.

## Random cluster actions
`testing/cluster_drill.py` starts a controller and three nodes of its own (stub Claude, stand-in llama-server) and plays a long random
list of actions on them: load, unload and change models, chats (any node, one node, in a project, Stop, again, delete), requests over
the outside API, tasks (planned by the stub Claude or a node, with models of their own, cancel, resume, messages, delete), projects,
pause and resume, node restarts and kills, a node removed and added again, controller restarts and kills. A stand-in person approves
plans, answers questions and resumes interrupted tasks. Every so often and at the end the cluster comes to rest and the rules are checked:

| Rule | What must hold |
| --- | --- |
| `loaded` | what the controller says a node runs is what the node's model server process is |
| `stuck` | no chat stays busy, no task stays planning or running, no node operation stays under way |
| `deleted` | a deleted chat, task or project is gone and nothing runs for it |
| `own-model` | a model a person loaded on a node is still loaded there, unless the node's History says why the load failed or a later API request named a model that no node had loaded |
| `answer` | every chat ends with an answer or an error, every API request ended, no reply was a 500 or an error without words |
| `leftover` | no slot held, nobody in line, no model setup, no job and no loan to a task is left behind |
| `crash` | no fault that ended a program, no data race (`--race`) |

The inside counts come from `GET /api/debug/drill`, which only a test build (`-tags e2e`) has. A list comes from its seed alone:
`python3 testing/cluster_drill.py --seed 7 --steps 100` plays the same list again (timing still differs, so a fault that needs luck
needs a few plays). A failed run writes `testing/drill-run/fail-<seed>.json` and keeps the logs and a snapshot of the controller's
state; `--replay FILE --times 3` plays it again, `--shrink FILE` cuts it down to a short list that still breaks the same rule,
`--runs 20 --go-on` plays twenty seeds. Runs side by side need their own `--dir` and `--port` (two ports each). 100 actions take 4 to
8 minutes, most of it waiting at the rests (a model goes back from a task two minutes after its node reconnected at the earliest).
Run it after changing how models, tasks, chats and nodes meet. It does not cover pooling, updates, several accounts, pictures or vLLM.

## Wrong and jumping clocks
`testing/clock_drill.py` (by hand, linux/amd64, about 2 minutes) runs controllers and nodes whose date moves while they run: nodes
years off, a controller that starts in 2020 or is three years ahead for a moment, and machines that sleep. It checks that nodes stay
online, saved tasks neither start nor get stuck, and nothing old is deleted. `testing/clock_build.py` makes the build it needs (Go's
`time.now` with an offset read from a file; the machine's own clock is not touched). Run it after changing anything that is deleted, expires or starts by date.

## A year without a restart
`testing/year_drill.py` (by hand, linux/amd64, about three hours; `DAYS=40` about 20 minutes) runs one controller and three nodes for a
simulated year and ends with a table of what kept growing: memory, goroutines, open files, every map and list in the program, logs, temporary
and state files, and the time the pages take. Two people and a script use it every day at 60 times the normal speed, and the nights go by at
5,000 times. What they make is deleted after a week, so whatever still grows grows with uptime. `TABS=1 NIGHT_SPEED=600 DAYS=30` does the same with
real browser tabs that are never closed. `testing/year_build.py` makes the build it needs (Go's runtime with a faster clock; the
machine's own clock is not touched). Run it after changing connections, background loops or caches. It cannot show real models, slow growth
in the kernel or a graphics driver, or disk wear.

## Lab checks (the real cluster)
`testing/prompt_eval.py` (read-only) scores Outpost's built-in prompts on real models through `/v1/chat/completions`, with plain rules and no judge model: the chat cluster tools (30 questions, right first tool, `tools`), the planner (20 requests, valid plan first try, `planner`), the agent fixer (5 one-line bugs in a 240-line file, valid first `edit_file`, `edit`), the subtask worker (6 subtasks, a parsing block for every assigned file and no other, `worker`), peer review (3 correct and 3 buggy subtasks, `review`) and memory suggestions (10 cases, `memory`). The prompt texts come from `testing/prompts/shipped.json`, which `TestShippedPrompts` (`cmd/outpost/prompt_shipped_test.go`) keeps equal to the Go constants: a PR that changes a scored prompt must regenerate it (`OUTPOST_UPDATE_PROMPTS=1 go test ./cmd/outpost -run TestShippedPrompts`), so the change is visible and the lab row can be re-run. Calls send a fixed seed. Without `--model` it scores every loaded chat model; it prints a table, exits 1 when a score drops more than 5 points (two cases in the sets of 5 to 10) against `testing/prompts/baseline.json` (per model id, with a hash of each prompt measured, so it also says which prompts changed since), and `--save-baseline` (or `--save-baseline --from prompt-scores.json` after a lab run) keeps the scores. In the Gitea lab it is the `prompts` tier of the features stage (checks `prompts.*`, row `prompt-quality-checks`, hand-started: tiers `prompts`, rows `prompt-quality-checks`; 30 to 60 minutes per model; scores in `prompt-scores.json`). Needs `OUTPOST_LAB_URL`, `OUTPOST_LAB_TOKEN` and `OUTPOST_LAB_FINGERPRINT`. `--nothink` (thinking off) and `--text-tools` (tools written as text blocks, `tools` probe) are experiments for P7 and P3, never saved as a baseline. The offline half runs in every `go test` (`prompt_eval_test.go`).

`testing/grade_tasks.py` runs 32 realistic project tasks (`testing/task_grade/tasks/`) from request to download on the cluster's own models and grades each with hidden checks: tier `tasks`, row `project-task-grades`, or by hand. The set, what a grade means, how to add a task and how to try it with a real model on one machine: [task_grade/README.md](task_grade/README.md). `testing/task_grade/selftest.py` checks the set itself (also part of `testing/lab_unit_test.py`).

`testing/chat_memory/` grades what a chat still gets right once it has grown past the model's context: eight conversations, 96 questions, a real model on a llama-server, no cluster needed. How to run it and how to read the result: [chat_memory/README.md](chat_memory/README.md). Every `go test` checks the files themselves.

`testing/grade_web.py` marks answers to 38 questions over a small saved web (`testing/web_grade/`): is the fact right, does the answer name the page that says it, and what happens with old, conflicting, missing and blocked pages. What `read_page` gives is checked with the unit tests (`TestWebGradeReading`); the answers of a real model by hand: [web_grade/README.md](web_grade/README.md).

`testing/grade_answers.py` grades answers from documents: 133 questions with known answers over a folder of 20 documents
(`testing/kb_grade/`), with search faults and model faults counted apart. The search half runs in every `go test`
(`TestStashGradeWords`); with real models, on a cluster or on one machine: [kb_grade/README.md](kb_grade/README.md).

`testing/lab_assume.py` (run by hand, not in the Gitea workflow) compares planners on eight vague requests ("back up my
photos"): once with the local planner (`auto`) and once with Claude if a key is saved. It never approves a plan, deletes its
test tasks, and writes `lab-assume-report.html` (`OUTPOST_LAB_OUT`): planned at once or asked, the assumptions, time to a plan.
Same `OUTPOST_LAB_URL`/`OUTPOST_LAB_TOKEN` as below; Claude costs a few cents (cap $0.50 per task).

`testing/lab_smoke.py` talks to a real controller over its API: version and nodes, **Check cluster** on every
online node (a failed step on an online node fails the run), `GET /v1/models` and one tiny chat message.
It needs only Python 3 and three environment variables (address, token, certificate fingerprint), so it also runs by hand:
`OUTPOST_LAB_URL=https://192.0.2.10:8443 OUTPOST_LAB_TOKEN=<API token> python3 testing/lab_smoke.py`.
`OUTPOST_LAB_FINGERPRINT` is required for an https controller (it pins the self-signed certificate; without it the run stops before sending the token and prints the value to check and save; `OUTPOST_LAB_INSECURE=1` skips it for a throwaway rig only).
Optional: `OUTPOST_LAB_REQUIRE` (node names that must be online) and `OUTPOST_LAB_SKIP_CHAT=1`.

**Full feature test (`features` stage).** `testing/lab_suite.py` runs one check per roadmap row. `testing/features/manifest.json`
maps every roadmap row (the frozen numbered table) and every `docs/roadmap/*.md` item to its lab checks (`testing/lab_checks/*.py`, `@check("id", tier)`), its rig scripts, the
other lab stages (`smoke`, `inspect`, `update`, `pool`) or a written reason it is manual. A Go test
(`TestRoadmapRowsHaveManifestEntries`) fails when a row has no entry, so every new feature must say how it is tested.
Run it by hand: `OUTPOST_LAB_STAGES=features OUTPOST_LAB_TIERS=read python3 testing/lab_smoke.py`.
Tiers (`OUTPOST_LAB_TIERS`): **read** (reads, plus model calls that store nothing; safe nightly), **account** (nightly too: signs in as the test user `lab-test-user` with a fresh random password each run through an invite link, checks what a plain account may do, and disables the user again; needs `OUTPOST_LAB_PASSWORD`, no extra secret), **write** (throwaway
`lab-test-<time>` chats, projects, saved tasks, memory, a group and one test user `lab-test-user` that is left disabled because users
cannot be deleted; deleted again at the end; hand-started only) and **cluster** (loads `OUTPOST_LAB_LOAD_MODEL` on
`OUTPOST_LAB_LOAD_NODE` and restores what was loaded; take a snapshot first; hand-started only) and **live** (real chats, file
reads and edits, 3D models, skills, recall, tasks and more on the models already loaded, checking the results; throwaway items as in
write, settings put back, model placement held at Loaded during the run so no model is loaded, needs `OUTPOST_LAB_PASSWORD`; 1 to 2 hours; hand-started only; `docs/roadmap/lab-live-feature-runs.md` lists the checks; `rows: lab-live-quick` runs a 10 minute selection of them, `docs/roadmap/lab-live-quick.md`). `OUTPOST_LAB_PASSWORD` (the admin
password) lets it use routes that refuse API tokens (users, sessions, TLS, backup, config export); without it those checks are
skipped, as is anything that needs a loaded model when none is loaded. `OUTPOST_LAB_ROWS=26,chat-cluster-tools` runs only those rows or items and
`OUTPOST_LAB_REPORT=path.md` writes the per-row table (pass, fail, skipped, rig only, other stage, NO CHECK). Against the local
rig, `python3 testing/e2e/labsuite.py` runs all tiers and checks nothing is left behind (it is in `run_all.sh e2e`).
To add a feature: add `docs/roadmap/<name>.md` (its front matter is the manifest entry; the numbered rows in `testing/features/manifest.json` are frozen), and add a check where the API can show it works.

`.gitea/workflows/lab.yml` runs it on a LAN runner: a Gitea instance keeps a **pull mirror** of this repository
and an `act_runner`/`gitea-runner` with the label `lab-runner` takes the job. It starts by hand or nightly, never when the mirror syncs a new commit (the nightly run uses the read-only stages `smoke,inspect,features` with the read and account tiers only; write, cluster, update and pool stay hand-started, never on a pull request). Each default run marks the dev commit the controller runs with the GitHub status `lab/features` (success or failure, report only) through `testing/lab_status.py` when `OUTPOST_GITHUB_STATUS_TOKEN` is set. GitHub never runs it (it only reads
`.github/workflows/`). Gitea lists the mirror's `.github/workflows/` files too, but they need `ubuntu-24.04` runners,
which the lab runner does not have, so they only queue (cancel them or disable those workflows in Gitea; never give
the lab runner that label, or it would try the release build). No cluster address or token is in the repository: they are Gitea secrets
(`OUTPOST_LAB_URL`, `OUTPOST_LAB_TOKEN`, `OUTPOST_LAB_FINGERPRINT`); a hand-started run can pick **cluster: lab2** to test a second, separate cluster with its own `OUTPOST_LAB2_*` secrets instead (see `testing/LAB.md`, step 3). Host jobs run as the runner's
user without isolation, so only point the runner at a mirror you control.
**To set this up on your own network from scratch** (mirror, runner machine, secrets, firewall troubleshooting, any OS mix), follow [`testing/LAB.md`](LAB.md). The runner is created by `scripts/lab-runner-setup.sh`, which is **untested on a real machine** (syntax-checked only).
**Stage `inspect`** (`OUTPOST_LAB_STAGES=smoke,inspect`, also the workflow default) adds read-only checks from
`testing/lab_features.py`: every online node with a graphics card can use it (none missing or unusable, no model on the processor, no processor-only build beside a card); every online node runs the controller's version; Pick best (`load-options`) returns exactly
one best pick that fits, and a GPU node's pick is not CPU-only; each node's model-sharing port is reachable from the runner
(the Windows firewall rule; `OUTPOST_LAB_SKIP_PEER=name,name` skips nodes the runner cannot route to); Mac node logs
have no Local Network block; Windows node logs show no service errors; the update check answers. Nothing is
installed, loaded or restarted. Warnings say what it cannot see: tray icons, Windows service survival over a reboot,
Defender, and Apple Silicon/Metal when no arm64 Mac is online. Stages for update/rollback and memory pooling
(which change the cluster and will be manual-only) are partly built:
**Stage `update`** (`testing/lab_update.py`) **restarts one node three times**. In the workflow, start it with Run workflow,
stages `smoke,inspect,update` and `update_node` set to a spare node; by hand set `OUTPOST_LAB_STAGES=update` and
`OUTPOST_LAB_UPDATE_NODE=<name>`. It is refused on a scheduled run. The node must be idle and the controller must hold a
release for its platform (Updates tab, or fetched from the update repository). It updates the node if it is older,
rolls it back to its previous copy, then updates it again, and after each switch checks the node is back on the right
version within `OUTPOST_LAB_UPDATE_TIMEOUT` seconds (600), lists the same model files, kept its node settings and reloaded
a loaded model within 5 minutes. A rollback holds auto-install at the version left; the stage puts the hold back as it was
(`POST /api/github-updates/hold`), even after a failure. Before each restart it waits until the controller lists no
transfers (`transfers` in `/api/state`: model downloads, uploads, copies to nodes) for up to `OUTPOST_LAB_TRANSFER_WAIT`
seconds (1800), and fails rather than cut one off. It never updates the controller.
**Stage `pool`** (`testing/lab_pool.py`) **changes two nodes**: set `OUTPOST_LAB_POOL_MAIN`, `OUTPOST_LAB_POOL_HELPER` and
`OUTPOST_LAB_POOL_MODEL` (a ready library model, ideally too big for main alone; the workflow has matching inputs).
Refused on a scheduled run. It checks that a pooled load is refused while pooling is off, switches pooling on, loads the
model on main with the helper lending (`OUTPOST_LAB_POOL_TIMEOUT`, default 1800 s) and waits until main's load operation
for that model turns ready *after* the request (the pool listing alone is not proof: the controller records the pool at
once, and main may already be serving the same model unpooled). It then checks that nobody else can use the helper:
for a **TLS pool** (both nodes report `peer.stream`), a pooling stream with a wrong token is closed without `OK` and the
plain pool port 50052 is not open; for a **plain pool**, the helper's RPC port closes a connection from the runner at once
(the main-node-only allow-list), and a TLS-capable pair that falls back to the plain path is a failure. It gets one chat
answer, reports generation speed (tok/s) on a longer answer, restarts the helper's Outpost in the middle of the pool and waits for the controller to put the pool back and the model to answer again (`OUTPOST_LAB_POOL_RESTART=0` skips this; never run on the real cluster yet), then switches pooling off and checks the pool dissolves (and a
plain pool's port closes). The pooling setting is put back and each node's own model is loaded again afterwards, even
after a failure. For a fair load time, pick a model main is not already running.
**Stage `share`** (`testing/lab_share.py`) **changes one node and the network model folder**: the share must already be
mounted on the controller and listed under Settings → Models → Model folders on the network. Refused on a scheduled run. It
downloads a small model (`lab-share-test`, Qwen2.5-Coder 0.5B, about 0.5 GB, no thinking phase; `OUTPOST_LAB_SHARE_REPO`/`_FILE` change it) with
"Store on the controller" into the folder that has **Download here** ticked (`OUTPOST_LAB_SHARE_FOLDER` picks one; if none is
ticked and one folder is reachable it ticks that one and unticks it afterwards, which is also the write check), checks the
library record points into the folder, that a rescan does not offer it again as found, loads it on `OUTPOST_LAB_SHARE_NODE`
(or `OUTPOST_LAB_LOAD_NODE`, the workflow's `load_node`; default an idle node) and gets one chat answer. Afterwards, even
after a failure, it unloads and deletes the model (Outpost deletes only folders it downloaded) and loads the node's own model back.
Not covered: a main restart mid-pool, more than one helper, Windows or macOS helpers, revoking the TLS token
when the pool ends (the runner never sees the real token).
The inspect and update stages passed on the real cluster on 2026-11-22; the pool stage ran on the real cluster on 2026-12-05 with the old check, which passed main's existing unpooled model as the
pool (fixed since; the new check has run only against a simulated controller); tray, phone, Windows install and real GPU loads are still by hand.

**Stage `benchmark`** (`testing/lab_bench.py`) **loads and unloads models** on the nodes it measures, one after another, and puts
each node's own model back. It times loads, first words, reading and writing, compares them with `testing/bench/history.jsonl`
and fails when a node got slower twice in a row. Refused on a scheduled run. See `docs/BENCHMARK.md`.

**`testing/model_library.py LIST.json`** (not a stage) **downloads a list of models and checks each on a node**: it fills the network
folder ticked **Download here** two downloads at a time, and for each model loads it on the best idle node, asks fixed questions
with known answers for its type (chat, code with a tool call, pictures, translation, embedding, reranker, speech, decision; a picture or clip
from picture and video models), unloads it, deletes the node's copy and loads the node's own model back. It never starts without such a folder, never copies a model that
would push a node over its storage limit (Outpost would delete the owner's models to make room), and stops when a node could not be
put back. A model that runs but answers too much wrong is recorded as weak, one that
does not start or answers mostly nonsense as failing. Results go to a JSON file and a progress page, which `OUTPOST_LIBRARY_PROJECT` also puts into a project's Artifacts; models with a result are skipped on the next start. A coding model's test
function runs as a command on a Linux node that allows commands, in its sandbox. The header lists the variables and the format of the list.

**Stage `chaos`** (`testing/lab_chaos.py`) **breaks one node, and the controller when you let it**, each time in the middle of a long chat
answer: set `OUTPOST_LAB_CHAOS_NODE` (or the workflow's `load_node`) to a node with a model loaded. Refused on a scheduled run; snapshot the
controller and that node first. Drills (`OUTPOST_LAB_CHAOS_DRILLS`, default all): `restart` (the Nodes page's Restart) and `unload` (its
model unloaded, then loaded again with its last load settings) need nothing more, so Run workflow with stages `chaos` runs them. The rest
need a command you write for your own network, kept out of the repository, run in a shell on the machine running the stage:
`netdrop` (`OUTPOST_LAB_CHAOS_NET_DOWN`, then after `OUTPOST_LAB_CHAOS_NET_SECS` seconds, default 60, `OUTPOST_LAB_CHAOS_NET_UP`, which
always runs), `reset` (`OUTPOST_LAB_CHAOS_RESET_NODE`, a hard power cycle), `ctl-restart` and `ctl-kill`
(`OUTPOST_LAB_CHAOS_CTL_RESTART`, `OUTPOST_LAB_CHAOS_CTL_KILL`); a drill without its command is skipped. For example, with a Proxmox VM
`OUTPOST_LAB_CHAOS_NET_DOWN='pvesh set /nodes/pve/qemu/302/config --net0 virtio=...,bridge=vmbr0,link_down=1'` (or the same through the
Proxmox API with a token from the environment), `OUTPOST_LAB_CHAOS_RESET_NODE='qm reset 302'`, and over ssh to the controller
`sudo systemctl restart outpost-controller` or `sudo systemctl kill -s KILL outpost-controller`. Each drill checks that the answer ends
within `OUTPOST_LAB_CHAOS_END` seconds (180) either answered again (another node, or the same one after a planned restart, with a note)
or with a plain error that says what happened, that half an answer is never kept as a whole one, that the node is back and ready with its
model within `OUTPOST_LAB_CHAOS_BACK` seconds (900) and answers a new chat. Afterwards no job may be left running, the node list may not
grow (a duplicate) and no chat or project may be missing. The controller drills wait for transfers first, like the update stage.
`OUTPOST_LAB_CHAOS_DELAY` (2 s) is how long the answer runs before the break and `OUTPOST_LAB_CHAOS_PROMPT` the question; an answer that ends
before the break fails the drill, and nothing is broken. The local rig
version with the fake model server is `testing/e2e/chaos.py`; the same stage runs against the rig with shell commands that stop and
start the rig's processes.

**Stage `attack`** (`testing/lab_attack.py`) **tries real attacks on the controller's sign-in and trust boundaries** and fails when one
gets through. It needs the admin password (`OUTPOST_LAB_PASSWORD`), is refused on a scheduled run, and is meant for a throwaway
cluster with a snapshot to roll back to: it makes two standing plain accounts (`lab-attacker`, `lab-victim`, switched off again at the
end), throwaway items named `lab-attack-...` and one extra node record (`lab-rogue-node`, removed at the end). Parts
(`OUTPOST_LAB_ATTACK_PARTS`, default all): `routes` calls every `/api/` route found in the checkout's source
(`OUTPOST_LAB_ATTACK_SRC`, default `cmd/outpost`) with no sign-in, made-up and limited credentials, the plain account's session and
token; `data` plants marker words in an admin's and another plain account's private items and fails if the attacker is ever shown
one; `sessions` reuses copied cookies after sign-out, a password change, a reset and *sign out everywhere*, sends writes from
another origin and uses a switched-off account's cookie and tokens on every route; `node` joins a node with a real join code and
has it report on another node's job, ask for its files, use its key as a sign-in and send malformed and oversized messages. It also
says it has a model loaded that nobody put there and reports (as a warning, not a failure) how many chats it was then sent: an
accepted risk in `docs/threat-model.md`. The rig version is `testing/e2e/attack.py`.

**Stage `round`** (`testing/lab_round.py`) **updates the whole main cluster**: snapshots through the Proxmox API, Update everything,
then the stages `smoke`, `inspect` and `features` with the live checks, and one short report. By hand only; without its settings it stops
before it changes anything. Setup: `testing/LAB.md`, "Main cluster round".

**Failed lab runs** open one GitHub issue per lab workflow and close it when what failed has passed (`testing/lab_issue.py`, the last step of
every `.gitea/workflows/` job; secret `OUTPOST_GITHUB_ISSUE_TOKEN`). Nothing from the log goes into it, because the repository is public.

**The soak** (`testing/lab_soak.py`, workflow `.gitea/workflows/lab-soak.yml`) is not a stage: it runs by itself in 20-minute slices for days
on the second, throwaway cluster, and refuses the main one. `testing/LAB.md`, "Soak", says how to start, pause and read it; the
script's header lists what a slice does and its variables. What counts as a leak, a restart or a crash is tested in
`testing/lab_unit_test.py`. To try it on the local rig, set `OUTPOST_LAB_CLUSTER=lab2` with the rig's address and a token, and shorten it with
`OUTPOST_SOAK_MINUTES=2 OUTPOST_SOAK_SETTLE=10`.

`testing/lab_status.py` runs as the last step of the Gitea lab workflow after a run whose stages included `update` passed: with the secret `OUTPOST_GITHUB_STATUS_TOKEN` it posts the commit status `lab/update` on the dev build's commit, which `promote.yml` requires when the repository variable `OUTPOST_REQUIRE_LAB` is `true` (docs/BUILDING.md). Without the secret it does nothing.

**Stage `uipass`** (`testing/lab_uipass.py`, read-only, about an hour) is a click-through of the real controller's web UI. `testing/lab_uipass_setup.sh` puts Python Playwright, Chromium and the system libraries Chromium needs in `~/.cache/outpost-uipass` on the runner, without root and without installing anything on it; the script also runs by hand from any machine that can reach a controller (`OUTPOST_URL` and a full-access `OUTPOST_TOKEN`). It opens every page in dark, light and phone width, then clicks every visible button, link, checkbox, menu item and tab in dark (every Settings section and the Nodes settings table included), plus whatever each click brought up: menu items, dialog buttons, panels. Three pages run at a time (`UIPASS_WORKERS`). The report lists the clicks per page and anything it could not reach. Clicks are followed two levels down (a menu, then the dialog it opens). The live check `live.ui-buttons` (rows input `lab-live-ui-buttons`) runs the same script on a chat, project and skill it makes itself, with writes to those three let through. Every request that is not GET or HEAD gets a 503 inside the browser and never reaches the controller, so it changes nothing. It reports script errors, failed reads, sideways overflow and clicks with no visible effect in `report.txt` and `report.json`, with a screenshot per page and mode. The workflow log has the findings grouped by kind, each with its count and the first place it was seen, and the whole `report.txt` is kept with the run as the artifact `uipass-findings` for 30 days (it is printed in the log instead if the upload fails). Neither holds anything of the cluster's: `testing/lab_scrub.py` replaces ids, addresses, tokens and known names, and names a control by its text only when that text is the web UI's own wording. `report.json`, which holds everything, stays on the runner. With `OUTPOST_LAB_PASSWORD` set (the lab workflow sets it) it signs in once instead of using the token, so the pages only a signed-in person sees (users, API tokens, sessions, TLS, connectors, HTTP APIs) are clicked through too, and signs out at the end; with the token alone those routes answer 404 in the page and are listed apart. Saved model calls and the settings export are never opened.

## Not covered by any script (test by hand)
- Screenshots on the real nodes: Chromium on each platform (snap Chromium on Ubuntu, Chrome on Windows
  and macOS), the 390 px phone width in new headless mode, and `preview_command` apps.
- Windows: tray icon, install, web-UI update (needs a real Windows machine; Defender behaviour).
- **Windows check script** (`testing/windows/check-windows.ps1`) does most of the Windows items below for you on a real PC with the node service installed. In an **Administrator** PowerShell:
  ```powershell
  irm https://raw.githubusercontent.com/outpost-mp/outpost/dev/testing/windows/check-windows.ps1 -OutFile $env:TEMP\check-windows.ps1
  powershell -ExecutionPolicy Bypass -File $env:TEMP\check-windows.ps1 -Controller controller.example.local
  ```
  The Gitea **Lab (Windows)** workflow runs it with `-NoPrompts` every night on a Windows runner that is also a node, with `go test ./...` on Windows and a hand-started update stage (`testing/LAB.md`, "Windows lab runner").
  It checks the service (installed, running, automatic, LocalSystem, restart on failure, tray Start permission), the running agent against the newest one on disk, the folder locks (`icacls`-style rules on `C:\ProgramData\outpost`, `node.json`, `agent`, `control.json`), the firewall rule (TCP 8444, not tied to a program, Private/Domain) and network profile, Defender (detections and event log entries naming Outpost, exclusion), `node.log` (lock, panic, access-denied and error lines) and the Wake-on-LAN adapter setting. Then it asks you to do the person-only steps and checks each result: tray icon visible, **Quit** (service must stop) and **Start Outpost** (must start again), tray and web-UI Pause, a web-UI update (agent list changes, service running, locks and Defender checked again), Check cluster and Download diagnostics. Options: `-ThrowawayAccount` makes a standard local account, runs the same folder-lock probes as it and removes it again (no password to type, works as SYSTEM and with `-NoPrompts`; the lab's `account` stage); `-SecondAccount <standard account>` also tries to write and read the folders as that account (asks for its password once); `-RepoPath <checkout>` runs `go test -run 'Job|Windows' ./cmd/outpost` when Go is installed; `-NoPrompts` runs only the automatic checks; `-Reboot` writes a marker and restarts the PC after 60 seconds, then `-AfterReboot` checks the service came back before anyone signed in. It ends with PASS/FAIL/WARN/SKIP counts and saves a report in `C:\ProgramData\outpost-check` to paste back (no tokens or passwords are written; log lines mentioning a token, key or password are hidden). **Not covered by it:** the per-user (`--no-service`) folder lock, a clean-PC install with a pre-planted `agent` folder, NVDA, the BIOS Wake-on-LAN switch, SmartScreen first-run prompts and a Defender block of an update on the first node of a rollout. **Untested:** written without a Windows machine; only its syntax was checked (PowerShell parser on Linux), so the first real run may need fixes.
- Windows data-folder lock (review P2-16, `datalock_windows.go`), on a PC with a second standard account: after `install node` from an admin PowerShell, (1) as the standard account, creating a file in `C:\ProgramData\outpost` and in `C:\ProgramData\outpost\node\agent` must fail, and so must opening `C:\ProgramData\outpost\node\node.json`; (2) as the installing admin, the tray icon still shows status, Pause and Quit still work and **Start Outpost** works after Quit; (3) an update from the web UI still installs and the node comes back on the new version (`node.log` shows no "ignoring ... its owner is not" line); (4) on an install from before the lock, restart the service once and check `node.log` says the folder is now writable by SYSTEM and administrators only; (5) `icacls C:\ProgramData\outpost` lists only SYSTEM, Administrators and Users (read, no inherit). (6) before installing on a clean PC, as the standard account create `C:\ProgramData\outpost\node\agent` and run `icacls C:\ProgramData\outpost\node\agent /grant <account>:(OI)(CI)F`; install as the admin, then `icacls` on that folder and on `C:\ProgramData\outpost` must not list the standard account, and creating a file in `agent` as that account must fail.
- Windows install run again (`install_windows.go`, `install_procs_windows.go`), on a PC with the tray icon open: run the install command again; it must finish, the node must be online and no second icon may appear. With `--data D:\ai\node`: `outpost.exe` must be in `D:\ai\node`, a second account must not be able to change it, and only that folder may be in Defender's exclusions (`(Get-MpPreference).ExclusionPath`). After a fresh service install `node\agent` must hold a copy of the installed version. `outpost.exe uninstall node` must end the icon, and after `--no-service` the node too.
- Windows `--no-service` log: with a `node.log` over 10 MB and the node running, `node.log.old` must appear and `node.log` must start again small.
- Windows per-user folder lock (`lockUserFolder` in `datalock_windows.go`), on a PC with a second standard account and no Outpost service: as an ordinary account run `outpost.exe install node --no-service --join TOKEN`; it must print "Only your account and administrators can read or change"; `icacls C:\ProgramData\outpost` lists only SYSTEM, Administrators and that account; as the second account, creating a file in `C:\ProgramData\outpost\node\agent` and opening `node.json` must fail; the tray, Pause, Quit and a web-UI update still work. The lab's `install` stage does all but the tray icon, Pause and the update by itself (`check-windows.ps1 -PerUserInstall`, see `LAB.md`). On a per-user install from before this, restart the node once and check `node.log` says the folder is now writable by this account.
- Linux controller confinement (review P2-17, `install.go`, `install_migrate.go`), on the lab controller after a snapshot: (1) update from the web UI; `journalctl -u outpost-controller` shows "the controller's systemd unit is now confined ... restarting once" and the service comes back on the new version; wait three minutes and check `systemctl list-timers --all | grep outpost-unit-check` is gone, the unit still has `ProtectSystem=strict` and there is no `unit-confinement-failed` in the data folder; (2) `systemctl show outpost-controller -p ProtectSystem -p CapabilityBoundingSet` shows `strict` and the short list; (3) update again and roll back from the Nodes page; (4) scheduled backup writes a file; a folder outside `/mnt` is refused in Settings with the `--allow-write` command, and works after running it; (5) the built-in node (Settings → Nodes) loads a model and runs a task with tests, with `netns` among its sandbox layers; (6) an OpenSCAD render; (7) on a machine with an NVIDIA GPU, the built-in node still sees it. Run in a systemd container on 2026-12-09: steps 1 to 4 and the sandbox layers of step 5; not a model, a task, OpenSCAD or a GPU.
- Real GPUs and Vulkan/ROCm builds of llama.cpp, memory pooling across machines (including the off-by-default Settings switch against a real ggml-rpc-server).
- macOS: see [macOS hand test](#macos-hand-test-m1-mac-mini) below.
- Linux sandbox on the real nodes: Ubuntu 24.04 restricts unprivileged user namespaces with AppArmor (strict then falls back to Landlock TCP rules on kernel 6.7+, or refuses); check a node installed with `sudo` (root) and one run as an ordinary user, the node card badge, `go build`/`go test` with an Outpost-installed Go and a distro Go, git, Chromium screenshots (`visual.go` runs under the sandbox and may need `OUTPOST_SANDBOX_EXTRA_RO` or sandbox off on that node), and a test step with a download.
- Real Claude API cost figures.

- Windows experimental job-object limits (`OUTPOST_EXPERIMENTAL_WINDOWS_SANDBOX=1`): run `go test -run 'Job|Windows' ./cmd/outpost` on a real Windows machine and check a cancelled exec job leaves no child processes (Task Manager).
- Check cluster on the real nodes: a firewall that blocks the file-sharing port (the note's `ufw` / `New-NetFirewallRule` command), a node with a wrong clock, a Windows node's `echo` through PowerShell, and a node still on an older version (its Logs button says to update it).
- Node logs and Download diagnostics against Windows and macOS nodes (tray log path), and a nightly backup to an NFS folder that fills up or goes away mid-write (the Backup card and the *Backup failed* notification).
- One-node-first updates on the real cluster: a Windows node as the first node (Defender blocking the new exe should stop the rollout and leave the rest alone), a first node whose model takes minutes to load again, and GitHub auto-install with the rollout.
- The hung-model watchdog against a real llama-server that stalls (for example SIGSTOP the llama-server process during a call: after about 4 minutes it should be killed, restarted, and the subtask should move).
- Pause from the web UI on a node that also has a tray: the tray menu should show the web pause, and resuming from either side should clear it.
- The JSON-schema retry for local planners against the real llama.cpp builds Outpost installs (a build that rejects `response_format` should fall back silently; check `node.log`), and whether the schema slows a small model's plan noticeably.
- Hand-off zips opened in each assistant: Claude Code reads `CLAUDE.md`, Codex `AGENTS.md`, Gemini CLI `GEMINI.md`, Copilot `.github/copilot-instructions.md`, Cursor `.cursor/rules/*.mdc`. Only the file layout is unit-tested; none was tried in the real tools.
- `git apply` of a task's `.patch` on a project with CRLF files or binary files (binary changes are not in the patch).
- Model serving options on real llama.cpp builds: 8-bit and 4-bit context cache with flash attention on Vulkan, CPU and Metal; 2 to 4 calls at once on a big node (memory use, and whether two subtasks really run together); a draft model from the same family on the GPU desktop (is it faster?) and from a different family (the load should fail with llama.cpp's message); the prompt progress line on a CPU node with a long prompt.
- Chat and the `/v1` API with a real llama-server and a thinking model (reasoning folded away in Chat, `reasoning_content` in the API), and with real tools: Continue in VS Code, aider and Open WebUI pointed at `https://<controller>:8443/v1` with a chat-only token (each needs the self-signed certificate trusted), including one tool-calling request. Also check a chat waits rather than interrupting while a task keeps every node busy.
- Wake-on-LAN on the real cluster: the Wake button and the automatic wake for a waiting task, on a Linux node with `ethtool -s <nic> wol g` and the Windows GPU desktop (WoL on in the BIOS and the network adapter's power settings); a node on Wi-Fi (usually cannot be woken). Check which MACs each node reports (node card data in `/api/state`, `hello.macs`).
- Working hours on a node with a big model: outside the hours the model should stop within about a minute of the last call, and load again on the first task after the hours start. A scheduled task over a few days (daily at night) with a node planner, checking the Finished notification and that a still-running previous run causes a skip.
- Phone home-screen install (iPhone Safari and Android Chrome) against the controller's self-signed certificate: does it open full screen with the icon, or only as a bookmark? The live state stream through a reverse proxy, if one is ever put in front of the controller (it should fall back to polling within about 8 seconds).
- Screen reader pass (NVDA on Windows, VoiceOver on a Mac or iPhone): dialogs announced with their titles, task status announcements, the Ctrl+K search box.
- The catalog update from a real release: the first release built with this change carries `catalog.json`; a controller on that version or later should show "Suggested models: list from v…" in the Nodes page's update Details after its next check.

## macOS hand test (M1 Mac mini)

Written for the Apple Silicon Mac mini, which is already a node and the lab machine (it runs Claude Desktop with
Remote Control). Steps marked **(RC)** can run from a Remote Control session on the Mac in Terminal; steps marked
**(Mark)** need someone at the screen. Nothing here has passed on a real Mac yet. If a step fails, send back what the
step says, plus `sw_vers` and `uname -m`. Logs are in `/Library/Application Support/outpost/node` (`node.log`,
`node-console.log`). Report the results as a numbered list (pass, fail or skipped for each step).

1. **Service (RC).** `sudo launchctl print system/io.outpost.node | head -20` shows it running;
   `/Library/LaunchDaemons/io.outpost.node.plist` and `/usr/local/bin/outpost` exist. The running version is the
   newest copy in the agent folder, not `/usr/local/bin/outpost` (which stays at the installed version): `ps -axo pid,command
   | grep "agent/outpost-"` shows a version that matches the Nodes page. Reading `node.log` needs `sudo`; without it,
   use the node's **Logs** in the UI (lines since the last start). *Send back:* the output and the last 50 lines of `node.log`.
2. **Local Network (RC, then Mark).** RC: `node.log` has no `no route to host`, and **Check cluster** (or
   `curl` of `/api/state` with the lab token) shows the Mac online with its file-sharing port (8444) reachable.
   Mark: look in **System Settings > Privacy & Security > Local Network** for `outpost`, and say whether macOS ever
   showed a "find devices on local networks" prompt. *Send back:* the Check cluster lines for the Mac and a screenshot of the list.
3. **Keep-awake (RC).** `pgrep -fl caffeinate` shows exactly **one** `caffeinate -i -w <pid>` with the node's pid (before the
   2026-12-11 fix each update or rollback added one more; recheck the count after step 5);
   `pmset -g assertions | grep -i PreventUserIdleSystemSleep` lists caffeinate. Over the next night, `pmset -g log |
   grep -iE "sleep|wake" | tail -30` should show no system sleep while the node ran. This only proves something if
   `pmset -g | grep " sleep"` is not 0 (a Mac set never to sleep stays awake without caffeinate). *Send back:* those outputs.
4. **Metal and speed (RC, then Mark).** RC: the node's GPU in `/api/state` is the Apple GPU (`backend` `metal`).
   Load a 3B to 8B GGUF fully on the GPU, on this Mac only (`/v1` cannot pick a node, so a model loaded on
   two nodes may answer from the other one), and time a 256-token reply with the lab token. 2026-12-11 on
   1.5.2-dev: 25.5 tok/s with a 3B Q4_K_M; far below that means Metal is not used. Newer llama.cpp builds no longer
   log `ggml_metal_init` or `offloaded N/N layers`, so confirm with the `eval time ... tokens per second` line and
   GPU use during the reply (`ioreg -r -d 1 -w 0 -c IOAccelerator | grep -o '"Device Utilization %"=[0-9]*'`, about 90%). Mark: watch the GPU meter
   on the node card move during a reply. *Send back:* tok/s, the llama-server lines, and a screenshot of the card.
5. **Update and rollback (RC).** With a newer build available, update this node from the Nodes page update
   **Details** (or let the per-system first-node rollout pick it: it is the only Mac Apple Silicon node, so it is its
   own first node). Expect it offline briefly, back on the new version within 15 minutes, with no prompt on the Mac.
   Then **Roll back to vX** in Details: it returns on the old version. A rollback sets the cluster's update
   hold to the version you left (automatic install then skips it); clear it in **Settings > Updates** afterwards if
   that is not wanted. Snapshot rules for the lab VMs still apply if the
   controller is updated too. *Send back:* both versions and `node.log` around each restart.
6. **Add node dialog (RC).** Open **Nodes > Add node** and pick the **Linux / macOS** tab (or call the same endpoint
   the dialog uses): `darwin-arm64` is listed as present. On the **Stable** channel the command serves the release
   matching the controller's own version when the stored programs are newer (PR 516); on the dev channel it serves
   the newest stored build, so that part can only be checked on a stable controller. Do not paste the command yet.
   *Send back:* the dialog text or the endpoint's JSON.
7. **Menu bar item (Mark).** The Outpost item shows in the menu bar for the signed-in user; status, Pause and Quit
   work; **Start Outpost** after Quit asks for an administrator password and brings the node back. Before the 2026-12-11 fix
   `~/Library/Logs/Outpost/tray-console.log` said "no node config in /Library/Application Support/outpost/node; join
   first" and the item never started; check that line is gone on a build with the fix. *Send back:* a screenshot,
   that file, and `tray.log` from **Settings > Storage and backup > Download diagnostics**.
8. **Reboot with nobody signed in (Mark).** Restart the Mac and leave it at the login window: the node comes back
   online on the Nodes page by itself within a few minutes. (Claude Desktop and Remote Control stop until someone
   signs in.) *Send back:* the time it came back, or `node-console.log` if it did not.
9. **Uninstall and one-paste re-install (RC, only with Mark's OK: the lab node goes offline).**
   Run uninstall with the running agent copy (from step 1), not the older `/usr/local/bin/outpost`:
   `sudo "/Library/Application Support/outpost/node/agent/outpost-<version>" uninstall node` prints that the service was removed and the data kept; the plist is gone,
   `pgrep -x outpost` shows nothing, `/Library/Application Support/outpost/node` and `/usr/local/bin/outpost` remain.
   Then paste the one-paste command from step 6 (asks for the password once): "Downloading Outpost for darwin-arm64",
   the service is back, and the **same** node returns online with its models. `curl` sets no quarantine flag, so no
   Gatekeeper dialog may appear; if one does, send `xattr /usr/local/bin/outpost`. *Send back:* both outputs.
10. **Gatekeeper on a browser download (Mark, optional).** Download `outpost-darwin-arm64` from the GitHub release
    in Safari, `chmod +x` it and run `./outpost-darwin-arm64 version`: macOS should refuse it (unsigned by decision);
    `xattr -d com.apple.quarantine outpost-darwin-arm64` clears it. *Send back:* the dialog's exact wording.
