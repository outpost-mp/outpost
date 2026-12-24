---
title: Lab stage: a per-user Windows install, and a second account kept out
status: Built (this PR); passed on the lab's Windows VM (Windows Server 2022) on 2026-12-24
size: S
release: 1.0
manual: Runs only on the Windows lab runner (stage `install` of .gitea/workflows/lab-windows.yml); the C# part was compiled with Mono and the script parsed with PowerShell 7 on the build machine, neither of which is Windows
---
(2026-12-24, owner asked for it.) The per-user install (`install node --no-service`) and its folder lock (`lockUserFolder`, review P2-16) had never run on real Windows. The clean-install lab stage (`testing/lab_install.py`) now does it after its check of the service install, on the PC with that install removed. `check-windows.ps1 -PerUserInstall` makes a throwaway standard account and, as that account with its own profile, runs the release's installer. It checks:

- the installer succeeds without administrator rights, says the folder is locked, and installs no service;
- the sign-in entry in that account's registry is the expected command;
- the node runs as that account and connects to the controller;
- only that account, SYSTEM and Administrators have rules on, or own, anything in the folder;
- a second standard account cannot create files in the three folders or open `node.json` or `control.json`;
- Quit stops the node, and it starts and connects again.

Both accounts, their profiles and the extra node are removed, and the original node is put back as before. `OUTPOST_LAB_INSTALL_PERUSER=0` skips it.

Not covered: the tray icon and its menu, and Windows itself running the sign-in entry (the runner has no signed-in desktop; where the tray cannot start the node, the script starts it with the command the tray uses and says so with a SKIP line); a web-UI update of a per-user node; a per-user install by an account that is an administrator; Windows 10 and 11.

**Tray, by hand, 2026-12-24 (owner, on the lab's Windows Server 2022 VM, service install, signed in as Administrator, 1.5.15-dev.391):** the icon came up by itself at sign-in with the right status; pause and resume worked from the tray and the web UI, each showing the other's change; Quit stopped the node and it stayed stopped; Start brought it back online within seconds. Not checked: the tray as an ordinary account, Windows 10 and 11.

**Lab result, 2026-12-24 (Windows Server 2022 VM, lab run 408, release 1.5.16-dev.436):** the per-user part passed (20 PASS, 0 FAIL, 2 SKIP; both skips are the tray starting the node, which needs a desktop). The installer worked without administrator rights and set the sign-in and Start menu entries; the node ran as that account and connected; none of the 17 files and folders was owned by, or had a rule for, anyone else; the second account could not write to the three folders or open `node.json` or `control.json`; Quit and a new start worked; both accounts were removed. The run as a whole was marked failed by one check on the original node, see `windows-start-menu-entry.md`.
