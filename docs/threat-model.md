# Threat model

Last reviewed 2026-12-21 against `dev` (security audit of the whole repository). This page says what Outpost
protects, from whom, what each protection rests on in the code, and which risks are accepted. It is the
maintainers' own reading of the code, not an outside audit. [SECURITY.md](../SECURITY.md) has the short version
and how to report a problem; [security.md](security.md) has the route-by-route detail for accounts and tokens.

Outpost is built for a home or lab network: one owner, a few invited people, machines the owner controls.
It is not a hostile multi-tenant service and must not be put on the internet.

## 1. What is protected

| Asset | Where it lives | Why it matters |
| --- | --- | --- |
| The machines | The controller and every node | A node runs commands as its service account. Whoever controls the controller controls every node. |
| Secrets | On the controller: `secret.key`, encrypted cloud keys, git tokens and keys, SSH logins, HTTP API tokens, connector headers, API token hashes, sessions, node key hashes, the TLS key | Cloud spending, private repositories, other machines, sign-in |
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

Out of scope: root or physical access on the controller, an administrator (an admin can do everything by
design), denial of service from a device that is allowed to talk to the controller, and flaws in llama.cpp,
vLLM, Go or the operating system.

## 3. Boundaries and what holds each one

| Boundary | Actors | Held by | State |
| --- | --- | --- | --- |
| Browser to controller | A1, A7 | TLS; session cookie (`HttpOnly`, `Secure`, `SameSite=Strict`); sign-in lockout per person and per address, also on the change-password route; first-run setup only from the LAN; strict Content-Security-Policy with no inline code; uploaded files are never served as HTML or script; requests that change something from another origin are refused before any handler (`crossSiteSessionWrite`) | Sound |
| Token to controller | A6 | Tokens stored hashed, scoped (*chat*, *images*, *mcp*, *run*, full); a full token cannot manage tokens, sessions, certificates or backups, and approves a held plan only when made for that | Sound |
| Person to person | A2, A3 | Every item has an owner; `scopeRule` and `scopeGate` (`userdata.go`) refuse every `/api/` route not listed for plain users; another person's item answers 404; list handlers filter by owner; shared projects check a role per route (`projectshare.go`) | Sound in the code read; not yet used by a real household |
| Person to controller machine | A2, A3 | Paths from requests go through `safeJoin` (text and resolved links); writes are temp-file-and-rename; archives skip links; git runs with an allow-listed environment, no hooks, no account keys, https and ssh only; links in a cloned repository are kept as plain files | Sound after the 2026-12-21 fix (links in cloned repositories) |
| Person to node machine | A2 | The exec sandbox (Landlock, seccomp and a network namespace on Linux; a Job Object on Windows); a plain user's commands run only on nodes that confine files; code a chat model runs has the network closed unless the owner opens it; each task has its own build cache and only verified third-party packages are shared | Linux: sound. Windows and macOS do not confine files, so they are admin-only unless an admin ticks *everyone's commands* |
| Outside text to actions | A4 | Tools that change something ask first; an answer that read outside text cannot start a plan or skip a card (*Always allow* is ignored); SSH and HTTP API writes always ask; cloud and cluster actions follow the same rule; no remote images or connections from the page | Sound in the code read. Small local models follow injected text more readily than large ones, so nothing here relies on the model noticing |
| Node to controller | A5 | Pinned certificate, a key per node (stored hashed), single-use join codes; a node may report only on jobs sent to it and fetch only inputs of its own jobs; names and sizes a node reports are cleaned and bounded; files it returns are written through `safeJoin` and checked against their hashes | Sound. A hostile node can still lie about its own results and hardware, and sees the prompts and files of the jobs it is given |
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
- **People with *Can edit* on a project are trusted like its owner** for what its instructions and files say: their edits reach the owner's tasks and chats in that project as trusted text. Share for editing only with people you would let write your prompts.
- **Admins are all-powerful.** An admin can reset any account through an invite link and run commands on every node.
- **One shared model queue**, no quotas per person.
- **Sessions are kept on the controller's disk as they are**, so whoever can read the controller's data folder can act as a signed-in person until that session ends. API tokens and node keys are stored hashed.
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
