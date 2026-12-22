---
title: Lab stage: a second Windows account cannot get into the node folders
status: Built (this PR); see the note below for the first run on the lab's Windows VM
size: S
release: 1.0
manual: Runs only on the Windows lab runner (stage `account` of .gitea/workflows/lab-windows.yml); the C# part was compiled with Mono and the script parsed with PowerShell 7 on the build machine, neither of which is Windows
---
(2026-12-22, owner asked for the Windows second-account hand test to be run for him.) Step 1 of the folder-lock hand test in `testing/README.md` (review P2-16) needed a person with a second standard account. `testing/windows/check-windows.ps1 -ThrowawayAccount` now does it alone: it makes a local account that is a member of Users only, with a random password that is never printed or stored, signs in as it inside the script (`LogonUser`, then every probe runs while impersonating it, so it works when the caller is SYSTEM, where starting a program as another account does not), and removes the account in a `finally`. Probes: creating a file in `C:\ProgramData\outpost`, `node\` and `node\agent` and opening `node.json` must fail; `control.json` must be readable (the tray). Controls so a pass means something: the account can create a folder in `C:\ProgramData`, is not an administrator, and the probes ran under its name; otherwise the result is SKIP or WARN, not PASS. The lab workflow gets a by-hand stage `account` (never on the schedule; snapshot the VM first).

Still by hand, because they need a desktop session or a machine without the service: the tray (status, Pause, Quit, Start), the per-user (`--no-service`) lock, and the clean-PC install with a folder planted beforehand by another account.
