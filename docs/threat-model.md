# Threat model

Last reviewed 2026-12-22 against `dev` (security audit of the whole repository on 2026-12-21, then attacks tried against a running cluster on 2026-12-22, section 8). This page says what Outpost
protects, from whom, what each protection rests on in the code, and which risks are accepted. It is the
maintainers' own reading of the code, not an outside audit. [SECURITY.md](../SECURITY.md) has the short version
and how to report a problem; [security.md](security.md) has the route-by-route detail for accounts and tokens.

Outpost is built for a home or lab network: one owner, a few invited people, machines the owner controls.
It is not a hostile multi-tenant service and must not be put on the internet.

## 1. What is protected

| Asset | Where it lives | Why it matters |
| --- | --- | --- |
| The machines | The controller and every node | A node runs commands as its service account. Whoever controls the controller controls every node. |
| Secrets | On the controller: `secret.key`, encrypted cloud keys, git tokens and keys, SSH logins, HTTP API tokens, connector headers, API token hashes, session hashes, node key hashes, the TLS key | Cloud spending, private repositories, other machines, sign-in |
| People's work | On the controller: chats, projects, Artifacts, memory, task files | Privacy between accounts; loss through a bad update or backup |
| Compute | GPUs and memory on nodes | Other people's jobs, endless work |
| The update path | The GitHub repository, its CI and release files | Code that every controller and node will run |

## 2. Who might attack

| # | Actor | Starting point |
| --- | --- | --- |
| A1 | Someone on the LAN with no account | Sees the controller's HTTPS port and each node's peer port |
| A2 | A signed-in plain user | Can chat, start tasks, make projects, connect a git repository, upload files |
| A3 | A member of a shared project | *Can use* or *Can edit* on someone else's project |
| A4 | Text from outside | Web pages, search results, linked documents, repositories, connector and API results, model output. It cannot click, but it can try to steer a model that can act |
| A5 | A compromised node | A machine somebody else got into; it holds its own node key |
| A6 | An outside program with an API token | `/v1`, `/anthropic`, `/ollama`, `/mcp`, or a full-access token on `/api/` |
| A7 | Another web page in the owner's browser | Any site, or another program's pages on the same host name |
| A8 | Whoever can change what updates deliver | The GitHub account, CI, or a release's files |
| A9 | The author of an MCP server that runs as a program | Code an admin installed from npm or PyPI, which runs on a node |

Out of scope: root or physical access on the controller, an administrator (an admin can do everything by
design), denial of service from a device that is allowed to talk to the controller, and flaws in llama.cpp,
vLLM, Go or the operating system.

## 3. Boundaries and what holds each one

| Boundary | Actors | Held by | State |
| --- | --- | --- | --- |
| Browser to controller | A1, A7 | TLS; session cookie (`HttpOnly`, `Secure`, `SameSite=Strict`), stored hashed; sign-in lockout per person and per address, also on the change-password route; first-run setup only from the LAN; strict Content-Security-Policy with no inline code; uploaded files are never served as HTML or script; requests that change something from another origin are refused before any handler (`crossSiteSessionWrite`: by `Sec-Fetch-Site`, or by `Origin` from a browser that does not send it) | Sound |
| Token to controller | A6 | Tokens stored hashed, scoped (*chat*, *images*, *mcp*, *run*, full); a limited token is nobody under `/api/` (401 on every route, also at the gate; a saved-task token is its owner only on the two routes that start a saved task and read its status); a full token cannot manage tokens, sessions, certificates or backups, and approves a held plan only when made for that | Sound |
| Person to person | A2, A3 | Every item has an owner; `scopeRule` and `scopeGate` (`userdata.go`) refuse every `/api/` route not listed for plain users; another person's item answers 404; list handlers filter by owner; shared projects check a role per route (`projectshare.go`) | Sound in the code read; not yet used by a real household |
| Person to controller machine | A2, A3 | Paths from requests go through `safeJoin` (text and resolved links); writes are temp-file-and-rename; archives skip links; git runs with an allow-listed environment, no hooks, no account keys, https and ssh only; links in a cloned repository are kept as plain files | Sound after the 2026-12-21 fix (links in cloned repositories) |
| Person to node machine | A2 | The exec sandbox (Landlock, seccomp and a network namespace on Linux; a Job Object on Windows); a plain user's commands run only on nodes that confine files; code a chat model runs has the network closed unless the owner opens it; each task has its own build cache and only verified third-party packages are shared | Linux: sound. Windows and macOS do not confine files, so they are admin-only unless an admin ticks *everyone's commands* |
| Connector program to node, network and secrets | A9 | Its own namespaces and control group on one Linux node an admin picks, never the controller; read-only view of system programs and its own folder, scratch space in memory; no network but the listed host and port pairs, which the node connects to itself (never the machine itself or a cluster address); exact versions and hashes that the controller checks with the registry; install scripts never run; secrets go only to that node and only while it runs (`internal/sandbox/sealed*.go`, `internal/gate`, `internal/mcppkg`) | Linux: attack tests pass; not yet used with a published server. Other systems cannot run them |
| Outside text to actions | A4 | Tools that change something ask first; an answer that read outside text cannot start a plan or skip a card (*Always allow* is ignored); SSH and HTTP API writes always ask; cloud and cluster actions follow the same rule; no remote images or connections from the page | Sound in the code read. Small local models follow injected text more readily than large ones, so nothing here relies on the model noticing |
| Node to controller | A5 | Pinned certificate, a key per node (stored hashed), single-use join codes; a node may report only on jobs sent to it, answer only questions put to it and fetch only inputs of its own jobs; names and sizes a node reports are cleaned and bounded; files it returns are written through `safeJoin` and checked against their hashes | Sound. A hostile node can still lie about its own results, its hardware and which model it has loaded, and sees the prompts and files of the jobs it is given (accepted, section 5) |
| Node to node | A5 | Pinned peer certificates and short-lived grants for file transfer; pooling only over authenticated TLS with a pool token | Sound |
| Chat caches on nodes | A5 | AES-256-GCM in pieces with a key per chat that only the controller holds (`kvcrypt.go`); the key is never written to the node | Sound. The node holds the plain cache in memory while the model is loaded, as it must |
| Controller to update source | A8 | HTTPS to the configured repository; `SHA256SUMS` with an Ed25519 signature for stable releases; the version inside the binary must match and be newer; staged rollout with a first-node check; trial with automatic rollback | Stable: integrity and authorship (not against someone who can push to `main`). Branch builds: integrity only (accepted, see below) |
| Controller to its own data | - | Atomic writes with a previous copy; encrypted backups; the Linux service is confined by systemd to its data folder and named folders | Sound. A program rollback does not roll data back |

## 4. The paths that matter most

1. **The update path to every machine.** One bad release runs everywhere. Held by the signature, the version check, the staged rollout and the rollback.
2. **A plain user to the controller's files.** The controller holds every secret, so any way to read or write its files from an account is serious. Held by `safeJoin`, rename-only writes, and no links in controller-side folders.
3. **A plain user to a node's machine** through a task's or a chat's commands. Held by the sandbox on Linux and by keeping plain users off nodes without one.
4. **Outside text to an action with the person's rights.** Held by the ask-first rules; the person's click is the control.
5. **Another page in the browser** to a signed-in session. Held by the cookie rules and the cross-origin write check.
6. **Loss of people's work.** Held by backups (everything in the data folder except named caches) and atomic writes.

## 5. Accepted risks

These are known and left as they are, by decision:

- **Branch builds are not signed.** A controller that follows a branch (for example `dev`) trusts that branch's release files with a checksum only. Follow a branch only on a cluster you would rebuild.
- **Run code switched on by hand** may use a node without a sandbox, and treats files you upload as your own text.
- **People with *Can edit* on a project are trusted like its owner** for what its instructions and files say: their edits reach the owner's tasks and chats in that project as trusted text. Only the owner sets the project's test command, format check and Agent commands. Share for editing only with people you would let write your prompts.
- **A node is believed about itself.** The controller sends work by what each node reports: its hardware, its sandbox, its speed and the model it says is loaded. A node that was joined with a real join code and is later taken over can say it has a model ready and will then be sent other people's chats (their prompts and files, and its answers go back as the model's). It cannot read anything it was not sent, report on other nodes' jobs or reach the controller's files. Nodes that download models themselves are also sent the Hugging Face token when one is saved. Join only machines you control, and remove a node you no longer trust (its key stops working at once).
- **Admins are all-powerful.** An admin can reset any account through an invite link and run commands on every node.
- **No quotas per person.** People take turns at busy nodes, but nobody is limited in how much they use.
- **A connector program may misuse what it was given.** It can send the arguments of its calls and its own secrets to any site on its list, and a flaw in the Linux kernel could let it out: the seal is not a virtual machine. A small VM as its node limits the second.
- **The binaries are not code signed.**

## 6. Rules for new code

- A new `/api/` route is admin-only until it is listed on purpose; a new list route filters by owner itself.
- Routes outside `/api/` check the caller themselves, including that the account is still active.
- Commands for a person run on a node from `execNodesFor` or `execNodesForOwner`, never from `execNodes`.
- An address a person or a model supplied is fetched through `webClient`, which checks the address it actually connects to.
- A path from a request, a model, a node or an archive is joined with `safeJoin`; a file name from a node or a program is cleaned first. Files are written by temp file and rename.
- No symbolic links in folders the controller reads on a person's behalf: anything that brings a folder tree in (a clone, an archive) drops or flattens them.
- A size reported by another machine is checked (not negative, under the limit) before it is used; a download stops at its announced size.
- Text from outside is data: a turn that read it asks before it changes anything.
- A default never widens what a model can do on a node without a sandbox.
- Programs started on the controller get an environment built from an allow-list.
- Request bodies are read through `http.MaxBytesReader`. Secrets never go into logs, the diagnostics file, `/api/state` or a prompt.
- No slow work while holding the controller lock; follow the lock order (`TestLockOrder`).

## 7. What nobody has tested

Several real people on one controller; a real reverse proxy; command nodes on Windows and macOS; a restore of
a real backup onto a new machine; prompt injection against the local models people actually run; Safari.

## 8. Attacks tried against a running cluster

The lab stage `attack` (`testing/lab_attack.py`, [testing/README.md](../testing/README.md)) plays three of the actors
above against a real controller and fails when one gets through: every `/api/` route called with no sign-in, made-up
and limited credentials, a plain account's session and token, and a switched-off account's stolen cookie and tokens
(A1, A2, A6); private items of two other people that carry a marker word the attacker must never be shown, through
lists, search, the live page feed and ids put inside its own requests (A2); copied cookies after sign-out, a password
change, a reset and *sign out everywhere*, and writes sent from another origin (A7); and a node that joined properly and
then reports on another node's job, asks for its files, uses its key as a sign-in and sends malformed and oversized
messages (A5). It runs against the local rig in CI (`testing/e2e/attack.py`) and by hand against a throwaway cluster.

First run, 2026-12-22: every admin-only route, other people's items, stolen and switched-off credentials and the forged
node reports were refused (pictures and 3D models were tried with made-up ids only: the stage makes none). Two gaps
were found by the run and closed in the same change: a write with another origin's `Origin` header and no
`Sec-Fetch-Site` was accepted with a session cookie (old browsers; `SameSite=Strict` still applied), and a plain
account's limited token was told 403 or 404 instead of 401 by the route gate, which showed whether an id existed. A
third was found by reading the node code for the stage and is covered by a unit test, not by the stage: an answer to
the controller's question to one node was accepted from any node that knew the request id. A node that
only says it has a model loaded was sent other people's chats: that is the accepted risk in section 5, and the stage
reports it on every run.

On a real two-machine cluster the same day (before and after the fixes): the build from before them showed both gaps
live (a write with a foreign `Origin` reached another account's memory), and the fixed build refused them. That run
also showed that on a cluster with no cloud key, an account without the paid permission that asked for a cloud planner
was told 409 (no key) instead of 403; no task started, but the answer told it whether a key is saved, so for a request
that names a cloud planner the permission is now checked first. Not tried there: forged job reports (no node on that cluster ran commands).
