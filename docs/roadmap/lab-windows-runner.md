---
title: Windows lab runner (Gitea)
status: Built (this PR); no Windows runner set up yet, never run
size: M
manual: Runs only on a Windows Gitea runner that is also a lab node (.gitea/workflows/lab-windows.yml); proved by the first run there
---
(2026-12-13, Mark: "can we make a windows gitea checker?") A second Gitea Actions runner, on a Windows PC or VM that is also an Outpost node, runs `.gitea/workflows/lab-windows.yml` (label `lab-windows`, nightly at 08:45 UTC and by hand). Stage `node` runs `testing/windows/check-windows.ps1 -NoPrompts` on the node service installed on that machine (service, running agent, folder locks, firewall, Defender, `node.log`); `gotest` runs `go vet` and `go test ./...` natively on Windows, which no CI job does; `update` (by hand only, snapshot first) runs `testing/lab_update.py` on this machine's node and then the node check again, so a Defender block or a broken folder lock after an update shows. `scripts/lab-runner-setup-windows.ps1` sets up the runner: winget installs Git, Node.js, Python and Go machine-wide, gitea-runner is downloaded with a SHA-256 check, the runner folder is locked to SYSTEM and Administrators, and a scheduled task runs it as SYSTEM at boot.

Untested: the setup script and workflow have only been through the PowerShell parser and a YAML parser on Linux; the gitea-runner Windows download name is assumed to match the Linux one (`-BaseUrl` and `-Version` change it); `go test ./...` has never run on Windows, so the first `gotest` runs will likely find tests that assume Linux. Not covered: tray, reboot survival, a clean-PC install, a per-user (`--no-service`) node.
