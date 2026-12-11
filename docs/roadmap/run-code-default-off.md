---
title: Run code is off until you switch it on, then remembered
status: Built (this PR); untested with real local models and nodes
size: S
e2e: runcode.py, chatskills.py
---
Mark's decision after the 2026-12-10 security audit (it replaces `run-code-default-on`): Run code is off by default everywhere. When a person flips the Run code switch, on or off, that choice becomes how their new chats and project conversations start (`UserPrefs.RunCode`, `runCodeDefault` and `setRunCodeDefault` in `userprefs.go`; a controller without accounts keeps it in `Settings.RunCodeDefault`, which a config import never changes). The switch in a chat sets it (`handleChatRunCode`); the switch on a chat not yet created sets it through `POST /api/me/prefs` (`run_code`). A `run_code` value in a new-chat request decides for that chat only. Existing chats keep their setting; chats made while Run code started on by itself keep `RunCodeAuto` and stay on confining nodes until the switch is touched. Threads still copy their project chat. Tests: `exact_data_test.go`. Untested: real nodes and models, Windows and macOS.
