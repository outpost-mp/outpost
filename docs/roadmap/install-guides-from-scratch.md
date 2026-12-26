---
title: Install guides followed from scratch
status: Built (this PR); Windows, macOS and real cloud machines not tried
size: S
manual: The guides were followed by hand on clean machines; the program changes are messages, covered by unit tests
---
README, Getting started, Installing, Installing at first boot, Docker, and Moving the controller were followed word for word with the published release 1.6.0 and its container image, on clean Ubuntu 24.04 and 26.04 machines (containers running systemd). Install, first sign-in, two nodes, a small model, a chat, a project task, backup, restore on another machine, an update from 1.5.18 and uninstall all worked. The guides had gaps, fixed here:

- **Moving and restoring** left out the download and `chmod +x`, so the restore command failed with "command not found"; they also did not say that the backup needs a passphrase.
- **`outpost repin --controller`** does not exist in the installed program of a machine set up before 1.5.17, because updates from the web UI leave `/usr/local/bin/outpost` as it is. The guide and Troubleshooting now name the message and the way round (**Add node** again). For the same reason `outpost version` is no longer given as the way to see what a node runs.
- **Removing Outpost** was described nowhere. There is a section for every system and for containers, and `outpost uninstall` names the folder and the program it leaves (`uninstalledText`, `install.go`).
- **Docker:** the version given as an example (1.5.18) has no image; the link for `seccomp.json` led to a web page instead of the file; the Compose steps were only in the file; a backup restored as root cannot be read by a container started with `--user`.
- **First boot:** both cloud-init files were run by cloud-init for the first time, and work.
- **Tasks on small machines:** Getting started now says that a 2B model on a machine without a GPU can plan for ten minutes and rarely gets a task right.
- **Add node → Other ways** offers the Linux program for Arm machines too.

Untested: Windows and macOS, a real cloud provider or Proxmox, graphics cards, Unraid.
