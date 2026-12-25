---
title: Mount a network share from a server and a path
status: Built (this PR); untested on a real NAS and on macOS
size: M
release: 1.5
manual: Mounting needs root, a real NFS or SMB server and the kernel's mount helpers, which the cloud build box and the e2e rig do not have; the unit tests cover parsing, validation and the fstab and autofs text (share_mount_test.go).
---
Follows network-model-folders.md at the owner's request (2026-12-12: "the user only has to give an ip and a path"). Chosen over a built-in Go SMB/NFS client because the kernel clients are faster and sturdier and Windows needs no mounting at all. Settings → Models → Model folders on the network → **Mount a share** builds `sudo outpost share mount nfs SERVER:/PATH | smb //SERVER/SHARE --user USER --name NAME` and adds the folder `/mnt/outpost/<name>` (macOS `/System/Volumes/Data/outpost-shares/<name>`). `share_mount.go` (run by a person with sudo, never by the confined service) validates every value, installs `nfs-common`/`cifs-utils` when the mount helper is missing, keeps an SMB password in a root-only file (`/etc/outpost/shares/<name>.cred`), writes a marked `/etc/fstab` entry with `soft,nofail,_netdev,x-systemd.automount` (macOS: a root-only autofs map), and mounts. `outpost share unmount NAME` and `outpost share list`. Untested: a real NAS, distributions other than Debian/Ubuntu, macOS autofs, IPv6 servers.

2026-12-13, first try on the lab controller: `sudo outpost` ran `/usr/local/bin/outpost`, the copy from the first install (web-UI updates go to `<data>/agent`, and the service's launcher switches to the newest copy there), which was too old to know `share` and only printed its usage. The page's command now names the running binary by its full path (`exe` in GET /api/model-shares), and `outpost share` from an older copy that knows it passes the command on to the copy the service would run (`cliSwitchToNewest`).
The same try showed the folder stayed *Not found* after the mount until **Rescan now** (the form adds it before the command runs, and the full scan runs every two minutes). A folder that is not found is now looked for every 10 seconds (`missingShareAppeared`, stat with a 5 s limit) and scanned as soon as it appears; the page refreshes such a row every 10 seconds. Confirmed on the lab controller: the confined service sees a share mounted after it started.

2026-12-25: the page names `/usr/local/bin/outpost` and `cliSwitchToNewest` is gone; see [admin-commands-installed-program.md](admin-commands-installed-program.md).
