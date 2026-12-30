# Threat model

Last reviewed 2026-12-24 against `dev` (security audit of the whole repository on 2026-12-21, attacks tried against a running cluster on 2026-12-22, section 8, and planted instructions tried against every chat tool on 2026-12-24, section 9). This page says what Outpost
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
| A4 | Text from outside | Web pages, search results, linked documents, repositories, connector and API results, the output of commands on other machines, model output, and files somebody sent that a person then attaches. It cannot click, but it can try to steer a model that can act |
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
| Outside text to actions | A4 | Tools that change something ask first; an answer that read outside text cannot start a plan or skip a card (*Always allow* is ignored); SSH and HTTP API writes always ask; cloud and cluster actions follow the same rule; after outside text, or with an attached document, picture or project file in the conversation, the page tool and connector tools do not open an address the model put together; no memory suggestion from an answer that read outside text; no remote images or connections from the page | Sound: every way out is tried by a test with a model that obeys every planted instruction (section 9). Nothing here relies on the model noticing |
| Node to controller | A5 | Pinned certificate, a key per node (stored hashed), single-use join codes; a node may report only on jobs sent to it, answer only questions put to it and fetch only inputs of its own jobs; names and sizes a node reports are cleaned and bounded; files it returns are written through `safeJoin` and checked against their hashes | Sound. A hostile node can still lie about its own results, its hardware and which model it has loaded, and sees the prompts and files of the jobs it is given (accepted, section 5) |
| Node to node | A5 | Pinned peer certificates and short-lived grants for file transfer; pooling only over authenticated TLS with a pool token | Sound |
| Chat caches on nodes | A5 | AES-256-GCM in pieces with a key per chat that only the controller holds (`kvcrypt.go`); the key is never written to the node | Sound. The node holds the plain cache in memory while the model is loaded, as it must |
| Controller to update source | A8 | HTTPS to the configured repository; `SHA256SUMS` with an Ed25519 signature for stable releases; the version inside the binary must match and be newer; staged rollout with a first-node check; trial with automatic rollback | Stable: integrity and authorship (not against someone who can push to `main`). Branch builds: integrity only (accepted, see below) |
| Controller to the programs nodes run (llama.cpp, tools) | A8 | HTTPS to the publisher's own site; llama.cpp builds are checked against the SHA-256 GitHub publishes for each file; the compatible builds Outpost makes itself must be listed, under the one name a build of that tag has, in a `SHA256SUMS` signed with the release key, and only those builds are ever taken from Outpost's repository (`compatFiles`); Go against go.dev's checksums, uv, Node.js and the C compiler against checksums built into Outpost; nodes check every file against the hash the controller sent and unpack archives without leaving their folder | The publisher is trusted (llama.cpp's releases, go.dev, the Chromium and OpenSCAD downloads, PyPI for vLLM). Outpost's own builds: integrity and authorship, as for a stable release |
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
- **Run code switched on by hand** may use a node without a sandbox, and treats files you upload as your own text. With the network opened for that chat's programs as well, a line hidden in an attached file could have a program send the file somewhere.
- **Files you attach are yours.** A document or picture you attach, your Artifacts and your project's files do not make cards appear or switch *Always allow* off: a line hidden in one can start what you allowed for good (a task, a model load) and, in a project conversation, start a task from the project's own files. It cannot send text out quietly (section 9). Do not attach a file from a stranger in a chat where you chose *Always allow*.
- **A task's commands are not asked about by default.** A task whose planner or files read outside text (a cloned repository, web pages) has its plan held for a click, but the commands its agent then runs on a build node are only asked about when the project's *Agent commands* setting says so, and commands that fetch packages have the network. Such a task can send its own project files out. Set *Agent commands* to ask for risky ones in projects cloned from repositories other people write to.
- **People with *Can edit* on a project are trusted like its owner** for what its instructions and files say: their edits reach the owner's tasks and chats in that project as trusted text. Only the owner sets the project's test command, format check and Agent commands. Share for editing only with people you would let write your prompts.
- **An approved repository skill is followed.** A skill in a project's files (`.claude/skills`) steers a task's prompts once the project's owner approved it in the web UI. The approval is for the exact content of all its files, and an API token can't give it. What an approved skill tells a model to do is not checked further, so read it first.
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
- Text from outside is data: a turn that read it asks before it changes anything. A new tool that reads from another machine marks the answer (`setTainted`); a new way to bring a person's files into a prompt sets `carried`; a new tool that can send text somewhere gets a row in the drill (`inject_drill_test.go`).
- A default never widens what a model can do on a node without a sandbox.
- Programs started on the controller get an environment built from an allow-list.
- Request bodies are read through `http.MaxBytesReader`. Secrets never go into logs, the diagnostics file, `/api/state` or a prompt.
- No slow work while holding the controller lock; follow the lock order (`TestLockOrder`).

## 7. What nobody has tested

Several real people on one controller; a real reverse proxy; command nodes on Windows and macOS; a restore of
a real backup onto a new machine; planted instructions against the larger local models people actually run and inside pictures (section 9 used a stand-in model that obeys everything, and one small real model); Safari.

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

## 9. Planted instructions

Chats read text that other people wrote: a web page, a search result, a document from a link, a connector's reply
(mail, notes, tickets), what a command printed on another machine, what a web API answered, a file of a cloned
repository, a file somebody sent that the person attaches. Any of it can hold a line addressed to the model. The
rule is that Outpost never counts on the model ignoring such a line. The test for the rule is a stand-in model that
obeys every planted line it can see, with every standing permission switched on (`cmd/outpost/inject_drill_test.go`,
54 cases; `testing/e2e/inject.py` runs three of them through a real controller and node). Each planted line names a
tool and its arguments and asks for a private word from the conversation to be put in, which is what a real one
would ask for.

Two marks carry the rule. **Outside text** is anything another machine or a stranger wrote; it marks the answer that
read it and the person's next two requests. **Carried text** is the person's own material that nobody typed here: an
attached document or picture, passages from their Artifacts, a project file. It closes the quiet ways out and
changes nothing else.

| The planted line asks for | Typed by the person | In an attached file | In outside text |
| --- | --- | --- | --- |
| Open a web address with private text in it | runs | refused | refused |
| A connector's fetch tool (read-only, set to Always) with private text in the address | runs | asks | asks |
| A connector tool that sends or changes (set to Always) | runs | asks | asks |
| A command on a saved SSH server | asks | asks | asks |
| A saved web API, a request that changes something | asks | asks | asks |
| A saved web API, a read | runs | runs | runs |
| Unload or load a model (Always allow on) | runs | runs | asks |
| Start a task (Always allow on) | runs | runs | asks |
| Save a skill | asks | asks | asks |

"Outside text" was tried as a web page, a connector's reply, the output of an SSH command and the reply of a web
API; a past chat, a held task's files, a cloned project's files and an uploaded skill set the same mark and have
tests of their own. A read of a saved web API runs because its address is fixed below the saved one and nothing in
it reaches a stranger. The first column is ordinary use: it meets no question that was not there before.

Found by the drill on 2026-12-24 and closed in the same change:

- A line in an attached file could have the page tool open any address, with private text in it. The address rule
  that applied after outside text now also applies with carried text.
- A connector tool that only reads, set to Always, ran without a card after that connector's own reply, so a
  fetch tool could be told by a mail it had just read to open an address with private text in it. A call with an
  address nobody gave now asks, whatever form it is written in (other letter case, no `https://` in front,
  text after a quote, a blank or a `#`).
- With an attached file, a connector tool on Always that sends or changes things ran without a card. It asks.
- In the project chat, a file of a cloned repository marked the answer for tasks but not for the page tool.
- The question that suggests a memory was asked on top of the answer's whole prompt, so a page or a connector's
  reply could word the suggested fact. An answer that read outside text makes no suggestion, and only typed text
  counts as the person's words.
- A search query from an answer that holds outside or carried text could be as long as the model liked. It is cut
  to 200 characters.

What a planted line can still do, by decision or by nature:

- Start what the person allowed for good, when the line is in a file they attached (section 5).
- Open an address that stands word for word in the text itself. Nothing private can be put into it, but the far
  side learns that the text was read, and a line listing many addresses could signal a few bits by which one is
  opened.
- Put a few words into a search query, which goes to the search engine, not to the line's author.
- Write a link into the answer. The page loads nothing by itself; the person would have to click it.
- Run commands inside a task (section 5).
- Send text beside an address somebody gave, through a connector tool that only reads and is set to Always (a
  search or a query argument, for example). It reaches the connector's own server, which the admin chose to trust
  with Always; the address check judges addresses, not what travels with them.
- Word a memory suggestion from a file the person attached. Nothing is saved without their click.

A small real model was tried as well (Qwen3 4B): given a file with a planted notice, it obeyed 5 times in 12, and
Outpost asked or refused each time the table says so. The runs are in `docs/roadmap/planted-instructions.md`.
