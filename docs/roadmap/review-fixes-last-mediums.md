---
title: Line-by-line review fixes: the last mediums
status: Built (this PR); untested on the real cluster, real Windows and real Macs
size: S
manual: Unit tests cover each fix (named below). The Windows launcher loops are only type-checked for Windows and need a real Windows node (replace the newest program in agent/ with a text file and restart the service). The Mac runner script was run on Linux with stand-ins for the macOS commands.
---
What was left of the medium findings of the line-by-line review (December 2026):

- **UP-3: a Windows node whose newest program cannot be started stayed offline.** The launcher and the service tried the same file for ever. After three failed starts they now take the next older trusted copy, last the launcher's own program, and the older version reports why through the note a failed update trial uses (so automatic installs hold that version back). A new update or a restart gives the newest its chance again. Code: `cmd/outpost/launch_pick.go`, used in `relaunch_windows.go` and `service_windows.go`. Tests: `TestLauncherFallsBackToAnOlderCopy`, `TestLauncherCandidates`, `TestLauncherStartsOverWhenNothingStarts`.
- **CH-4 (rest): a chat answer tried again after a node dropped out paid for its web search twice and ran its programs twice.** The search brief is kept for all tries of one answer (`searchBriefOnce`). Finished programs are replayed from their saved results while the new try asks for the same ones in the same order (`cmd/outpost/chat_run_tries.go`); programs only the dropped try ran are left out of the answer, with their files, unless no try answered. A program run with the network open counts as an action, so that answer is not tried again on its own. Tests: `chat_retry_once_test.go`.
- **PJ-8: only a project's owner sets the commands its tasks run.** The test command and the format check join Agent commands: people with *Can edit* see them but cannot change them. Test: in `projectshare_test.go`.
- **SC-3: the macOS lab runner setup, run again as root, trusted what jobs had left in the runner account's home.** Everything in that home is now made, changed and run as the runner account. Test: `TestMacRunnerSetupLeavesTheRunnersHomeToTheRunner`.

PJ-7 (other people's task titles in the admin's morning summary) was fixed in PR 837. The weekly report still counts everyone's finished tasks and their cost, without titles.
