# Security notes (multi-user update, 2026-12-05)

This page replaces the old standalone audit write-up for the multi-user release (1.0.0 and later). It is the
maintainers' own reading of the code, not an outside audit, and it lists what each control rests on, so a change
can be checked against it. Threat model: a home or lab network you trust more than the internet, one owner, and
a few people you invited.

## Who can do what

| Caller | How it is recognised | What it can reach |
| --- | --- | --- |
| Admin (browser) | Session cookie (7 days; the controller stores only its SHA-256, `sessions.go`) | Every `/api/` route |
| User (browser) | Same cookie; the session carries the user id | Only the routes in `userAny` and items they own (`userdata.go`) |
| API token | `Authorization: Bearer opt_…`, stored hashed, owned by the person who made it | By scope: *chat*/*pictures* (the `/v1`, `/anthropic`, `/ollama` APIs), *mcp* (`/mcp`), *run* (headless saved tasks), *full* (acts as its owner on `/api/`) |
| Node | Join code once, then a node id and secret over a pinned TLS connection | The node protocol only |

## What the multi-user gate rests on

1. **Fail closed.** `scopeRule` returns *admin only* for every `/api/` route not listed in `userAny` or matched as an owned item
   (`/api/<kind>/{id}/…`). A new route is therefore admin-only until someone lists it. `scopeGate` runs before every handler.
2. **Owned items.** Tasks, chats, projects, saved tasks, Artifacts, groups, pictures, 3D models and memories carry an owner.
   Asking for another person's item answers 404, the same as a missing one. Projects add a role check for shared projects.
3. **Lists are filtered by the handler**, not by the gate (`/api/state`, `/api/tasks`, `/api/chats`…): a new list route must filter
   by owner itself. This is the part most likely to be forgotten; `userscope.py` (e2e) checks the existing ones.
4. **Tokens act as their owner** and are removed when the owner is disabled. A *full* token cannot manage tokens, sessions,
   certificates or backups.
5. **The `/v1`, `/anthropic`, `/ollama` and `/mcp` APIs** are outside the `/api/` gate and use their own check (`authAPI`, the MCP
   handler). The MCP server's calls on tasks and chats go
   through the same gate as the web UI's (`gateRoute`), so an ordinary account reaches only its own. The `/v1` APIs only run models; chats
   continued with `previous_response_id` belong to the token's owner.
6. **Paid cloud models** are refused for people without the permission, in the planner choice and in chat and web search.
7. **Requests from other web pages.** The session cookie is `SameSite=Strict`, so pages of other sites cannot use it. Another
   program on the same host name or address (a different port) counts as the same site to a browser, so on top of that every
   request that changes something and is marked by the browser as coming from another origin (`Sec-Fetch-Site`) is refused
   with 403 before any handler runs when it carries the cookie or goes to `/api/` (so sign-in, first-run setup and invite
   links are covered too; `crossSiteSessionWrite` in `security_headers.go`). A browser too old to send `Sec-Fetch-Site` is
   judged by its `Origin` header instead: a write that names another host or port, or `null`, is refused the same way
   (the origin must be `https` and its host and port must match the `Host` header, or `X-Forwarded-Host` behind a reverse proxy that changes `Host`). The model APIs with a
   token from a page of an allowed origin, and programs that are not browsers, are not affected.

## Found while writing this page (not fixed here)

- (Fixed 2026-12-21.) The model APIs (`authAPI`, the image API) now refuse a session or token whose account is gone or
  disabled; before, they relied on disabling a person also deleting their tokens and sessions.
- **Any signed-in person can make the controller fetch a link** (`POST /api/chats/doc-url`, web look-ups). Private and loopback
  addresses are refused unless an admin turns on *Let admins' pasted links reach internal addresses*, and then only for admins' own links
  (a plain user's links are always refused); redirects are re-checked.
- **Admins see only their own items** by design; there is no everyone's-tasks view. The Users page is the only cross-person view.
- **No quotas per person.** People take turns at busy nodes ([users.md](users.md#when-many-people-work-at-once)), so one
  person's waiting work does not hold up the others, but there are no limits on how much one person may use (dropped by the owner).
- **Sign-in lockout** is per person at an address (10 failures in 15 minutes) and per address (30). Wrong guesses at the
  current password on the change-password page count the same way. Behind a reverse proxy list the proxy under *Reverse proxies to
  trust*, or everyone shares one bucket.

## Secrets: where they are, and where they must not appear

Checked on 2026-12-24 with made-up secrets on a test rig (`testing/e2e/leaks.py`, nightly; rules for new code in `cmd/outpost/noleak.go` and `leaks_test.go`).

- **Stored as a hash, never readable again:** account passwords, sessions, API tokens, node keys, invite, share and approve links.
- **Stored encrypted on the controller** (with `secret.key`, which lies beside them, so the protection is against a copied file, not against someone who has the whole data folder): cloud keys, the Hugging Face and GitHub tokens, the notification token, the messaging bot token, connector headers and sign-ins, settings of programs used as connectors, SSH logins, HTTP API tokens, git tokens and deploy keys, the backup passphrase.
- **Stored as typed:** the notification topic address, the webhook address, the heartbeat address and a connector's address. Admins see them again in Settings so they can change them. Each of them can be a login in itself (a webhook address, a topic nobody else knows, an address with `?api_key=`), so they are kept out of logs, error messages, the settings export and what a connector's answers hand to a model. Put a connector's key in its header, not in its address, when the service lets you.
- **Never sent to a node:** all of the above, with two exceptions: the settings of a program used as a connector go to the one node that runs it, and the Hugging Face token goes to a node that downloads a model itself, only when one of the files cannot be had without the token, and only in memory.
- **What another service repeats:** a connector, a saved HTTP API or a cloud planner that answers "invalid key sk-..." has that key (as typed, and in the usual encodings) replaced by `(hidden)` or `[token removed]` before the answer reaches a model, a chat, a log or the saved error.
- **A project's deploy key** is written to `git-keys/` in the data folder only while git talks to the remote; the folder is emptied at every start and is not in backups (the encrypted key in the project is).
- **Programs Outpost starts** (llama.cpp, vLLM, uv, the browser, the built-in node, the PDF reader, a command on a node whose sandbox is off) do not get environment variables whose names say they hold a login (`*TOKEN*`, `*SECRET*`, `*PASSWORD*`, `*_KEY`, `SSH_AUTH_SOCK` and the like). A sandboxed command gets only a short list of variables, as before. If a command needs a token, give it in the task, not in the node's environment.
- **A sign-in that fails with a name no account has** is noted in the audit log without the name: people type their password into the name box.
- **The built-in node** on the controller runs commands only where the sandbox keeps them out of the controller's own files (Linux with Landlock, sandbox not off); elsewhere tasks and **Run command** use other nodes.
- **A model's extra arguments** may not make llama-server write prompts to the node's log or disk or replace its key (`--verbose`, `--log-file`, `--log-prompts-dir`, `--cache-disk`, `--lookup-cache-dynamic`, `--kv-offload-dir`, `--api-key`, `--api-key-file` and their short forms, and a `--verbosity` above 3).

Not secret by design, so mind what you type there: the audit log keeps SSH commands as typed; a support bundle made with **Include task prompts** ticked holds task prompts; kept model calls (off unless an admin turns them on) hold what models were sent; an admin can open any chat.

Known and left as they are (see `docs/roadmap/secret-leaks.md`): a command on a node can read the command lines (not the environments) of other processes on that machine; a join code is on the command line of a node started by hand and in the download link of the Add node dialog until it is used or runs out; proxy addresses with a login in them are passed to commands, which need them.

## Other controls (summary)

- Passwords: PBKDF2; invite links expire in 24 hours; the last admin cannot be demoted or disabled; an audit log (`audit.log`).
- SSH servers (optional, admins only): the controller can run commands on machines an admin saved. Logins are encrypted on the controller, the host key is pinned and must be trusted by an admin first, every command a chat model asks for needs a click (no Always allow), and each run is in the audit log. A command has the full rights of the user it signs in as on that server, so use a limited user. See [chat-and-api.md](chat-and-api.md#ssh-servers-running-commands-on-other-machines).
- Telegram and Discord (optional, off until an admin connects a bot): the controller connects out, nothing connects in. An app account is tied to an Outpost account by a single-use 10-minute code plus a confirmation in the signed-in browser, by its permanent number, and only one-to-one chats are read; anyone else gets no answer. Every message is checked against the account as it is now and goes through the same access rules as the web UI. Plans held for a click, settings, model loads and SSH cannot be reached from it. The token (part of the address at Telegram, a header at Discord) is taken out of every error. See [operations.md](operations.md#telegram) and [Discord](operations.md#discord).
- Hermes and OpenClaw (optional, each off until an admin installs it): third-party programs that run commands, so each account's copy runs in a systemd unit of its own: an account number no other program has, no rights, a read-only root folder of its own instead of the controller's files, a system-call filter, memory and process limits, and no network. Its only ways out are sockets that belong to that one account: the model and MCP routes (as that account; it holds no key) and a web proxy that connects to public addresses only, checked after the name is looked up. Over MCP a copy reaches its own account's tasks only, an admin's copy too (an admin's token reaches every person's), and it approves a plan of that account only where **Let MCP approve plans** is on (off unless an admin turns it on). With that on, text a copy read on a web page can end in commands on the nodes, which are outside the seal and inside the home network, without anybody's click. Either way, a message it sends to a task of its account that is already running steers that approved work. Each app's page is served on a port of its own (8446, 8447) to signed-in browsers only, never to API tokens; Outpost's cookie is not passed on, the app cannot set one, and what its page kept in a browser is cleared at the first visit after each sign-in. A page left open from an earlier sign-in is refused until the app is opened from Outpost again. **After that, such an old tab counts as the new person's page**, so on a shared computer close the tabs of Hermes and OpenClaw before somebody else signs in. OpenClaw trusts its proxy to say who is there, so any program inside a copy could act as its owner; they all run as that owner's one system account anyway. The download is checked against the hashes in its manifest, which comes from Docker Hub (OpenClaw: GitHub's registry) over TLS; the makers' signature is not checked. Known and left: a page that turned hostile can sign you out of Outpost. It cannot read a sign-in, and it cannot write one directly, but a browser keeps only so many cookies for one address, so such a page can push yours out and put in another one, of an account on this Outpost that whoever is behind the page can sign in to: you would then be working as that account without noticing, until you look at the name in the sidebar. Only a host name of their own for the apps would end that. Also known and left: a router that answers its admin page on the home's public address can be reached there.
- The session cookie is named `__Host-outpost_session`, so that no page on another port of the controller can put another one in front of it. The name before it is still accepted and replaced at the next visit.
- HTTP APIs (optional, admins only): chats can call web APIs (Gitea, Forgejo, GitHub, Proxmox, others) with a token an admin saved. The token is encrypted on the controller, added by the controller and scrubbed from replies, so the model never sees it; a request can only go below the saved address; a self-signed certificate is pinned and must be trusted first; every write a chat model asks for needs a click (no Always allow); each request is in the audit log. A request has the full rights of the token, so give it only the scopes you need. See [chat-and-api.md](chat-and-api.md#http-apis-gitea-forgejo-github-and-proxmox-from-chat).
- Browser: strict Content-Security-Policy with no inline code, `X-Frame-Options` (same-origin only, for the project pane),
  `nosniff`, no referrer. The controller closes idle connections after 2 minutes.
- Windows node folder: `C:\ProgramData\outpost` is writable by SYSTEM and administrators only (the service runs the newest program in `agent\` as SYSTEM, and a default ProgramData folder lets any local account write there), and the service ignores programs owned by anyone else. Untested on real Windows. A per-user install (`--no-service`) locks the folder to that person, SYSTEM and administrators instead (also untested on real Windows).
- Linux controller service: runs as root but confined by systemd: the file system is read-only except the data folder, `/mnt`, `/media` and folders named with `--allow-write`; no mounting, kernel modules, tracing other processes or switching accounts (capability allow-list); `/etc/shadow`, sudo rules and root's ssh keys hidden. It can still read other files root can read; Outpost deliberately adds no account of its own to the machine. Installs from before this are confined by their first update unless the unit was hand-edited. Checked in a systemd container, not on the real controller.
- Nodes: pinned certificate fingerprint; sandboxed command execution (Landlock and seccomp on Linux, a Job Object on Windows); commands started by a plain user only run on nodes that confine files (Linux), unless an admin turns on "Everyone's commands" for a Windows or macOS node; the node's model server needs a random key that commands cannot read, an answer that read web pages or a document from a link cannot start a task's plan or skip an action card without a click, (this includes text that reached it through a thread, a git project's files, or pages the planner read; documents you upload or paste, and pictures, are not counted), and nodes that pool memory or run the picture server (it has no key) take no commands unless their sandbox is strict;
  pooling traffic over authenticated TLS (row 57); nodes keep no job data after a job, except chat caches encrypted with a per-chat key that only the controller holds ([Chat caches on nodes](chat-and-api.md#chat-caches-on-nodes)).
- Files: the controller's data folder is closed to other accounts (0700), and task records and attachments in it are written 0600. Downloads of llama.cpp and stable-diffusion.cpp are
  checked against the SHA-256 GitHub publishes when there is one; models against the hash of the source.
- Updates: SHA256SUMS from the same release, and an Ed25519 signature over it (`SHA256SUMS.sig`, made by the build workflow, checked by controllers that follow the default repository once the public key is built in; does not cover someone who can push to `main`). The binaries themselves are not code signed, by decision.

## Untested

A real multi-person household, a real reverse proxy, Windows and macOS nodes, and Firefox/Safari behaviour of the UI.
