---
title: Service lockdown, second pass (Linux controller unit and Windows per-user folder)
status: Built (this PR); Linux checked in a systemd container (install, migration, update, rollback, backup, built-in node start); not run on the real controller; Windows compiled only
size: M
release: 1.0
manual: The unit text, the old-unit recogniser and the icacls arguments have Go tests; a real systemd and a real Windows PC are needed for the rest, and both hand tests are in testing/README.md
---
(2026-12-09, follow-up to `controller-service-confinement` and `windows-data-folder-lock`, full review P2-17 and P2-16.)

**Linux controller.** The first confinement could be undone from inside: the service kept every root capability (so it could mount the read-only folders writable again) and `/var` stayed writable (so it could write root's crontab). The unit now uses `ProtectSystem=strict` (writable: the data folder, `/mnt`, `/media`, private `/tmp`), a capability allow-list without mount, module, trace, raw I/O or account-switching rights, `ProtectKernelModules`, `ProtectKernelLogs`, `ProtectHostname`, `RestrictRealtime`, native system calls only, and hides `/etc/shadow`, sudo rules and `/root/.ssh`. `CAP_SETFCAP` stays because the kernel asks it of root before a command may start in a user namespace (the exec sandbox's no-network layer). `nvidia-modprobe` runs as a privileged pre-start step so the built-in node's GPU still works without module rights; that line is untested on a machine with an NVIDIA GPU.

`install controller --allow-write DIR` (repeatable) allows a folder outside those; the saved backup folder and folders allowed earlier are added automatically; running the install command again keeps `--listen`, `--data`, `--advertise` and `--setup-allow-from` from the existing unit instead of going back to the defaults. Saving a backup folder now proves a file can be created there and names the command when it cannot.

**Existing installs migrate themselves** (`install_migrate.go`): an updated controller that runs as the `outpost-controller` service from a unit exactly as an older installer wrote it rewrites the unit and restarts once. A unit with any other line is left alone with a log line. Before writing, and in the installer too, a throwaway `systemd-run` unit with the same rules must start; where it cannot (some LXC containers) the migration does nothing and the installer installs unconfined and says so. The old unit is kept as `outpost-controller.service.before-confinement`. A unit with the first confinement (`ProtectSystem=full`) cannot rewrite itself (`/etc` is read-only for it); it logs that the install command should be run once.

**What would break:** a backup folder under `/srv`, `/var` or `/opt` set up between 2026-12-05 and this change on a machine whose install command was run in that window (it was writable under `full`); a hand-made `ReadWritePaths` drop-in keeps working. A scheduled backup folder is carried over by the migration and the installer, so only a folder changed afterwards needs `--allow-write`.

**Windows.** A per-user install (`--no-service`) now locks `C:\ProgramData\outpost` to that person, SYSTEM and Administrators (`lockUserFolder`), at install and once at the next node start for existing installs. It runs without administrator rights, so a folder another account made first is reported, not fixed. The service path is unchanged.

**Proposal, not built: a dedicated `outpost` account for the controller.** It would also stop a compromised controller reading files root can read. Cost: the data folder and backup folder change owner (a one-time chown by the installer or the migration), every command that writes the data folder as root (`reset-password`, `reset-user`, restore) must hand files back, the built-in node needs the `video` and `render` groups for a GPU, and a port under 1024 needs `AmbientCapabilities=CAP_NET_BIND_SERVICE`. Worth doing after the confined unit has run on the real controller for a while.

Not done: a system call filter (Chromium and llama.cpp vary too much to promise a list); the Windows launcher `outpost.exe` planted before the first lock is still not detected.
