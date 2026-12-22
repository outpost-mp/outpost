---
title: Line-by-line review fixes: updates and start-up
status: Built (this PR); untested on the real cluster, real Windows and real Macs
size: S
manual: Unit tests cover each fix (named below); the Windows launcher and service changes are only type-checked for Windows and need a real Windows node (Quit from the tray of a --no-service node that has taken an update).
---
Fixes from the line-by-line code review, update path and start-up:

- **UP-1: Quit from the tray restarted a Windows `--no-service` node.** "Quit" and "start the newest copy" were both exit code 75, so the launcher started the node again with no tray icon, and a controller that refused to start on newer data was respawned in a tight loop. A deliberate quit under the Windows launcher is now 76 (`quitExitCode`, `childExitAction` in `cmd/outpost/update.go`). 75 stays "relaunch" because the launcher is the installed program and can be older than the child it runs; a launcher from the previous release ends on 76 without restarting. A launcher running an older child (after a rollback) still restarts it on Quit. Test: `TestQuitAndRelaunchExitCodesDiffer`.
- **UP-2: a half-written `agent/outpost-<version>.tmp` was started as the newest version** on Linux and macOS. Such leftovers are no longer listed, and the self copy goes through `agent/.selfcopy`, which older releases ignore too and which is removed when the copy fails (`copyIntoAgentDir`). Tests: `TestLeftoverTmpCopyIsNotAVersion`, `TestCopyIntoAgentDirLeavesNothingBehind`.
- **UP-3 (part): the Windows service leaked a job handle on each failed start.** Closed now. Falling back to an older copy when the newest cannot be started is not built.
- **UP-4: automatic install left the controller on the old version until the next check.** It now waits for the one-node-first rollout it started and updates the controller in the same run; if a first node fails, the controller is left alone (`autoInstall`, `waitRolloutEnd` in `cmd/outpost/controller_ghupdate.go`). Tests: `TestAutoInstallUpdatesControllerAfterItsNodes`, `TestAutoInstallLeavesControllerWhenFirstNodeFails`.
- **CC-1: a `secret.key` that could not be read was replaced by a new key**, which made every stored key and password unreadable. A key is made only when the file is missing; otherwise the controller stops with a message naming the file (`readSecretKey`, `checkSecretKey` in `cmd/outpost/controller_settings.go`). Tests: `TestSecretKeyIsNeverReplaced`, `TestSecretKeyCreatedOnce`.
- **CC-3: a certificate pair that failed to load was replaced by a new certificate**, cutting every node off. A pair is made only when both files are missing; otherwise the controller stops with a message (`loadOrCreateCert` in `cmd/outpost/main.go`). Test: `TestLoadOrCreateCertNeverReplacesAPair`.
- **SC-1: Dependabot pull requests went to `main`.** Both entries in `.github/dependabot.yml` now have `target-branch: dev`; security updates still open against `main`. Test: `TestDependabotTargetsDev`.
