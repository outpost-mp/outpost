---
title: "Lab stage: custom data folder and first update on Windows"
status: Built; passed on the lab's Windows VM (2026-12-25)
size: S
release: 1.0
manual: Runs only on the Windows lab runner (stage `datadir` of .gitea/workflows/lab-windows.yml)
---
The three Windows fixes of `node-read-install.md` were checked by unit tests only. The stage `datadir` (`testing/lab_datadir.py`) checks them on a real Windows node with nobody at the PC, and always puts the original node back:

- **Custom data folder.** It installs a release from before the fix with `--data C:\outpost-lab-data\node` and shows, as a throwaway standard account, that this account can replace the program that runs as SYSTEM. After an update `node.log` must say to run the install again; that install must keep the folder and the node, and the same kind of account must then be able to change nothing (`check-windows.ps1 -ProbePaths`).
- **Missing data folder.** `install node` with a join code must stop, join nothing and leave the service as it was.
- **First update.** A fresh install must keep a copy of itself. An update that ends right after each start must go back to that copy by itself, and after a real update Rollback must return to it.

The versions it needs are made from the installed program with another version number of the same length, so nothing is uploaded to the controller.

**Lab result, 2026-12-25 (Windows Server 2022 VM, lab run 523, 1.6.1-dev.577, old release 1.6.0):** every check passed in 3 minutes. The ordinary account could replace the old release's program and could change nothing after the second install. The bad update was started 3 times and the node went back by itself; the controller shows why. The original node came back with its id and settings.

Not covered: an update that runs but is never accepted by the controller (it takes 10 minutes; unit tests only), the tray icon, and Windows 10 or 11 (the lab VM is Windows Server 2022).
