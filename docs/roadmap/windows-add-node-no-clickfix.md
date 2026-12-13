---
title: Windows Add node command that security add-ons do not flag
status: Built (this PR); command run in PowerShell 7 on Linux against the e2e rig (pin, checksum, bad code, wrong pin); untested on real Windows (PowerShell 5.1 and 7)
size: S
release: 1.0
manual: Go tests (TestInstallCommandsNotClickFix, TestPSCommandPinsAndChecks) plus a hand run of the command in pwsh against the rig; needs a real Windows paste
---
(2026-12-13, Mark's screenshot) Copying the Windows command in Add node made uBlock Origin warn "blocked a potential ClickFix attack", because the command started `powershell -NoProfile -ExecutionPolicy Bypass` and ran `iex` on a downloaded script, the exact shape ClickFix filters look for. The Windows command is now a PowerShell-native paste (`& { ... }`) that runs no downloaded script: a small C# helper fetches over HttpClient pinned to the controller's certificate fingerprint, the command checks the exe's SHA-256 and runs `outpost.exe install node --join`. It also works on PowerShell 7, where the old `ServicePointManager` pin did not compile. The dialog says what the command does, Other ways has Download links for the programs (served with a proper file name), and the Linux `curl | sh` command was checked against the same filter and is not flagged. Code: `psCommand` in `controller_install.go`, `web/dialogs.js`, `web/index.html`.
