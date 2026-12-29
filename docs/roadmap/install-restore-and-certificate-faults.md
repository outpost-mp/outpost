---
title: Faults in installing, restoring, certificates and update waves
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: Needs root, systemd, a shared disk or a dropped SSH connection; unit tests cover each fault, with a stand-in for systemctl
---
Nine faults from an outside read of the code, each checked in the source and held by a test:

- **`install node --data DIR` took over the whole of DIR.** With DIR the top of a shared disk, other people's files changed owner (on
  Windows the folder was locked for all but administrators). A folder that holds other things than a node's is now refused
  (`nodeFolderOK`, and on Windows `lockRootOK` for the folder above it, when that is the one that gets locked), and in a node's folder only Outpost's own entries change owner (`nodeOwnDirs`, `nodeOwnFiles` in `install_paths.go`).
  **Rule for new code:** a new name in a node's data folder goes on that list; `TestNodeOwnNamesAreComplete` looks for it.
- **`install controller --restore` forgot the installed service's data folder, address and port** (`readControllerFlags`). With
  `--no-service` they are still left out of it.
- **`outpost reset-password` could leave the controller stopped** when the SSH connection dropped or the command was killed between the
  stop and the start. The same for a restore with `--force` and a dropped connection.
- **After two crashes within an hour, a normal restart or update also kept interrupted tasks waiting for Resume.** Now only a start right
  after a crash does.
- **The ntfy access token went to the new server when only the address was changed.** It is removed, as an import already did.
- **A certificate for `media.nas` could not be made on a machine called `nas`.** The machine's own name is left out of the authority when
  nobody listed it and it is in the way. When both are listed, the page says that they do not fit together: allowing both would open every
  name that ends in `.nas`, which for a machine called `dev` is a public ending.
- **A `secret.key` that does not fit was not noticed when bot tokens were the only thing stored** (`storedSecrets` now reads `messaging.json`).
- **An import did not turn off a switch that is off in the file**, because the export left it out. Four switches are still only ever turned on by
  a file (`exportedOnlyOn`): local-only mode, the built-in node, the pause of all schedules, and keeping the controller's copies of models. Settings stored
  the other way round (`memory_off`) are not written as false, which would switch on what somebody switched off.
- **A busy node's second chance in an update came almost at once in a small cluster.** The update now waits up to 10 minutes
  (`rolloutBusyWait`) for the jobs to finish, and updates each busy node as soon as it is idle.
