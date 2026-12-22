---
title: Sandboxed commands cannot reach the node's local sockets
status: Built (this PR); tested on a real Ubuntu 26.04 node running as root
size: M
release: 1.0
checks: security.sandbox-local-sockets
---
Finding SB-1 of the 2026-12 line-by-line review, owner approved 2026-12-22. A sandboxed command could connect to any unix socket the node's account may use (its D-Bus session, `docker.sock`, a tmux server) and have the program behind it start something outside the sandbox, in basic and in strict mode. Landlock's file rules do not cover that before ABI 9 (Linux 7.1).

- The sandbox child now runs in its own mount namespace, with a root that holds only the folders the policy lists, at their usual paths. Everything else (`/run`, `/tmp`, home folders, other jobs) does not exist for the command. Code: `internal/sandbox/root_linux.go`.
- Looking up names keeps working: `/etc/resolv.conf` is shown where its link points, and a command with the network open may use the sockets of systemd-resolved, nscd and Avahi. Where the sockets are hidden, a command without the network no longer can, which also closes a way to send data out through name lookups.
- Each command has its own `/dev/shm` and terminals (part of finding SB-10).
- In a sandbox that uses a namespace the command now sees its real user id, not root.
- On Linux 7.1 and newer Landlock closes the same sockets as a second layer; abstract sockets are closed from Landlock ABI 6 on.
- A node reports the layer `sockets` when it can do this.

**Not covered:** a system that blocks user namespaces for ordinary programs (Ubuntu 23.10 and later through AppArmor) with a kernel older than 7.1, when the node does not run as root. It behaves as before, without the `sockets` layer. Abstract sockets stay reachable below Linux 6.12 while the network is open. Adding an AppArmor rule through the installer was considered and not chosen (owner, 2026-12-22): those systems wait for a newer kernel. **Untested:** the Linux 7.1 Landlock rule (no such kernel here), Fedora, NixOS, nscd and Avahi lookups, accounts that come from sssd or LDAP (their lookup sockets are hidden), a GPU test with `OUTPOST_SANDBOX_EXTRA_RW`.
