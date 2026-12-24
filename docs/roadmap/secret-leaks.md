---
title: Passwords, tokens and keys that leak
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
release: 1.0
e2e: leaks.py
---
A search for secrets in everything that leaves or stays (2026-12-24, cloud rig only, made-up secrets). `testing/e2e/leaks.py` puts a recognisable secret into every place that takes one (58 of them: account passwords, sessions, API tokens of every kind, join codes, node keys, invite links, cloud keys, the Hugging Face, GitHub and notification tokens, webhook and heartbeat addresses, connector headers, address keys and OAuth client secrets, SSH logins, HTTP API tokens, git tokens and a deploy key, both backup passphrases, secrets typed into a chat, a task, an SSH command and a command on a node, and the environment of the controller and the node), uses them against stand-in services that answer with an error repeating everything they were sent, and looks for each one, as typed and hex, base64, UTF-16 and percent-encoded, also inside zip and gzip data, in: every file of both data folders, both logs, temporary folders, the backup, the support bundle, the settings export, the audit log, every list the app serves (to an admin, another ordinary account, a Chat only token and nobody signed in; the GET routes come from the access table, so a new list is covered without a line), command lines and environments of every process the two started, what a command on the node can read, the node process's memory, and what the models were sent. A secret may be seen only where the script's `ALLOWED` list says so, each line with its reason; anything else fails the nightly run. Two readers also went through the controller and the node code (17 findings, none high).

Found and fixed here (`cmd/outpost/noleak.go`, tests in `leaks_test.go`):

- A webhook address, notification topic or heartbeat address (each a login in itself) was written to the controller's log and returned in the error when the service could not be reached, went into the support bundle with the log, and was in the settings export. Errors now name only the host (`hideAddr`); the export leaves the three addresses out and an import keeps the controller's own.
- A connector whose server repeated what it was sent ("invalid key ...") put the header value into the connector's saved error, into tool results for the model and into chats of people who are not admins; an address with `?api_key=` leaked the same way when nothing answered. Everything a connector client returns (results, tool descriptions, errors) is now cleared of its header, its address keys, its sign-in tokens and, for a program used as a connector, the program's own settings, in the usual encodings.
- A password typed into the name box of the sign-in page was written to the audit log as the name of the failed sign-in. A name no account has is no longer written down.
- llama.cpp, vLLM, uv, the browser, the built-in node, the PDF reader and commands on a node with the sandbox off inherited the whole environment of the service or shell, tokens and keys of the machine's owner included. They now get it without the variables whose names say they hold a login (`envNoSecrets`; `TestEveryChildEnvironmentIsDecided` fails for a new unlisted `os.Environ()`).
- A model download from an address with a key could show that address to every signed-in person, in the log and in the notification when the connection failed after a good first answer (controller and node).
- The Hugging Face token was sent to a node for every download the node did itself. The controller now asks for the file without the token first and sends it only when that is refused.
- A project's deploy key was written to the system's temporary folder for every git command, local ones too, and stayed there when the controller was killed. It is now written only for commands that talk to the remote, into `git-keys/` in the data folder, which is emptied at every start.
- A removed or replaced key stayed readable (encrypted, or as typed for the addresses) in the second copy of `settings.json` or `project.json` until the next save. The copy is brought up to date at once.
- The built-in node ran commands as the controller's own account without file confinement on macOS, Windows, old kernels or with the sandbox off, beside `secret.key`. It now refuses commands there.
- A model's extra arguments could make llama-server write prompts to the node's log or disk or replace its key; those arguments are refused.
- `node.json.prev` (the key for the controller a node left through the tray) was never deleted.

Left as they are, for the owner to decide:

- A sandboxed command sees the command lines of other processes on the node (the host's `/proc`, no process namespace), and the sandbox policy travels on the command line of `sandbox-child`. Environments are not readable. Closing it needs a process namespace in the sandbox, a change to a risky area that deserves its own PR and a lab run.
- Commands that get the network in the strict sandbox on a node that lends memory can reach the pooling ports on loopback.
- A token given to a node to copy a model from another node also opens that node's collected job files for as long as it lives, to someone who knows a job id.
- The join code is in the Add node dialog's download link (`?t=`) and on the command line of a node started by hand; it is single use and runs out.
- Proxy addresses with a login in them (`HTTPS_PROXY`) are passed to commands and model programs, which need them to work.
- The audit log keeps SSH commands as typed, and the notification, webhook and connector addresses are stored as typed and shown to admins.

Untested: the real cluster, Windows and macOS (file modes, service environments, the built-in node guard there), real llama-server output at its default verbosity, a real gated Hugging Face model, real OAuth sign-ins and real programs as connectors on the rig (the Go tests cover the shared code).
