---
title: Windows node check script
status: Built (this PR); not run on a real Windows PC
size: S
manual: It is itself the manual test helper; it needs a real Windows PC with the node service, an Administrator PowerShell and a person for the tray and update steps
---
(2026-12-10) `testing/windows/check-windows.ps1` runs the Windows hand tests of `testing/README.md` as one script: service, running agent, folder locks, firewall, Defender, `node.log`, then guided tray Quit/Start, Pause, web-UI update, Check cluster and diagnostics, with optional second-account probe, Go job-object tests and a reboot-survival pair (`-Reboot`, `-AfterReboot`). It prints PASS/FAIL/WARN/SKIP and saves a report to paste back. Chosen over Gitea checks (Mark, 2026-12-10: run by hand this first time) because it needs no SSH, WinRM or Windows runner. Only the PowerShell parser has seen it (on Linux). Not covered: per-user folder lock, clean-PC install, NVDA, BIOS Wake-on-LAN, a Defender block of an update.
