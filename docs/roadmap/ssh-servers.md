---
title: SSH servers: run commands on other machines from chat and the command line
status: Built (this PR); untested against a real OpenSSH server and on the real cluster
size: M
e2e: sshservers.py
---
Owner asked 2026-12-14: "add the ability for it to ssh to a server and run commands if told to". An admin saves servers under Settings > API keys > SSH servers (name, address, user, port; a key pair Outpost makes per server, or a password, stored encrypted on the controller and never sent to nodes or the browser). The host key is pinned: nothing, not even the login, goes to a server until an admin has trusted the fingerprint, and a changed key blocks the server until it is trusted again. In an admin's own plain chat answered by a node's model the `ssh_run` tool asks on the existing card before every command (no Always allow; no answer is no); `/ssh <server> <command>` runs at once; `outpost ssh SERVER -- COMMAND` does the same from the command line through `POST /api/ssh-servers/{id}/run`. Output is marked as outside text, every run is in the audit log, commands have a time limit (60 s, at most 10 min), an output cap (256 KB per stream) and a length cap (2,000 characters, 20 lines, no control or invisible characters). An admin's Full access API token may list and run; changing servers is session-only. The time limit also covers a server that signs in and then stops answering. The controller connects (`golang.org/x/crypto/ssh`, vendored, compiled in); Local-only mode applies. No terminal, file copy or forwarding; not in project conversations or tasks; never with a cloud model.

Code: `cmd/outpost/ssh_servers.go` (store, host keys, connecting, routes), `ssh_chat.go` (tool and card), `cli_ssh.go`, `web/sshservers.js`. Tests: `ssh_servers_test.go` runs a small SSH server in the test; `testing/e2e/sshservers.py` uses `testing/e2e/sshstub`. See `docs/chat-and-api.md`.

Untested: a real OpenSSH server, real local models choosing the tool, the real cluster, Windows and macOS controllers, Firefox and Safari.
