---
title: Lab stage: a Windows install over a folder another account planted
status: Built (this PR); see the note below for the run on the lab's Windows VM
size: S
release: 1.0
manual: Runs only on the Windows lab runner (stage `install` of .gitea/workflows/lab-windows.yml); the C# part was compiled with Mono and the script parsed with PowerShell 7 on the build machine, neither of which is Windows
---
(2026-12-22, follows `windows-second-account-lab-stage.md`.) Step 2 of the folder-lock hand test in `testing/README.md` (review P2-16): on a PC without Outpost, another local account makes `C:\ProgramData\outpost` before the install, so it owns the folder and can leave rules and programs in it. The clean-install lab stage (`testing/lab_install.py`) now does that with nobody at the PC. `check-windows.ps1 -PlantFolder` makes a throwaway standard account which, as itself, makes the folder, gives itself full control of everything made in it later, and leaves `agent\outpost-99.0.0.exe` (a line of text, named like the newest agent) and a `tray-sid` file naming itself. The unchanged one-paste install then runs. `check-windows.ps1 -PlantedFolder` checks that the planted program is gone, that `tray-sid` no longer names the account, that nothing under the folder is owned by the account or has a rule naming it, and, signed in as that same account, that it cannot create files in the three folders or open `node.json`; then it removes the account. The account's password is random, never printed or stored (the second step sets a new one).

Not covered: what the account could do in the moment between the installer writing `node.json` and the lock (a known limit named in `datalock_windows.go`), folders planted as links to other places, and Windows 10 or 11 (the lab VM is Windows Server 2022).
