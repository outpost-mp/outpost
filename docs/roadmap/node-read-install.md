---
title: Whole-node read, install, Windows service and updates
status: Built; the data folder and first update fixes passed on a real Windows node (2026-12-25), the rest is untested on real Windows and macOS
size: M
manual: Windows and macOS parts need a real machine; the hand tests are in testing/README.md. What decides is in plain functions with unit tests (`install_paths_test.go`, `relaunch_keep_test.go`, `install_links_test.go`, `rotlog_test.go`)
---
All node code was read line by line on 2026-12-25 by nine readers. This is the part about installing, starting and updating.

**Fixed**

- **Windows service: the first update after an install had no way back.** Nobody kept a copy of the installed version, so
  an update that did not start, or could not connect, left the node offline until somebody went to it. The node keeps
  that copy itself now, also under an older launcher. It keeps none while an older version is pinned.
- **Windows with `--data` outside a folder called "outpost":** the program that runs as SYSTEM lay beside the locked
  folder, where other accounts could replace it, and Defender skipped the whole parent folder. The program is inside the
  locked folder now. An older install goes on working and says in its log to run the install again, which moves it.
- **Windows: installing again** failed while the tray icon was open, and left the service stopped. The running program is
  moved aside, and after any error what ran before is started again.
- `install node` run again forgot a `--data` folder (and `--user` on Linux) and joined as a new node with no models. It
  keeps both. Root takes such a folder only when it belongs to the service's account, so a link put in its place is refused.
- A join code that this machine already used is recognised, so an install that failed half way can be run again.
- `--data` with a relative folder or a trailing backslash gave a service that looked elsewhere or did not start.
- Uninstall leaves no tray icon behind on Linux, and ends the tray and a per-user node on Windows.
- Windows per-user nodes: `node.log` could not be rotated, and each try deleted `node.log.old`.
- macOS: the installer could leave `~/Library/LaunchAgents` to root; the menu bar item could miss a change.

**Found and left**

- A `LaunchAgents` folder that an earlier install left to root is not repaired.
- An earlier, wider Defender exclusion is not removed; the installer prints the command for it.
- A tray icon opened for the service stays on the old version after an install, until the next sign-in.
- Settings in `systemctl edit` drop-ins are not read when `--data` and `--user` are kept.
