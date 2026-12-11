---
title: Run code is off until you switch it on, then remembered
status: Built (this PR); untested with real local models and nodes
size: S
e2e: runcode.py, chatskills.py
---
Mark's decision after the 2026-12-10 security audit (it replaces `run-code-default-on`): Run code is off by default everywhere. The default and the chat switch are separate (Mark, 2026-12-10): switching Run code on in a chat also sets the person's default on, switching it off changes that chat only, and the default itself is a checkbox under Settings, Defaults (`pref-run` in `web/settings.js`), which is the only thing that turns it off again. The default is how their new chats and project conversations start (`UserPrefs.RunCode`, `runCodeDefault` and `setRunCodeDefault` in `userprefs.go`; a controller without accounts keeps it in `Settings.RunCodeDefault`, which a config import never changes). Switching on in a chat sets it (`handleChatRunCode`); the switch on a chat not yet created does the same through `POST /api/me/prefs` (`run_code`). A `run_code` value in a new-chat request decides for that chat only. Existing chats keep their setting; chats made while Run code started on by itself keep `RunCodeAuto` and stay on confining nodes until the switch is touched. Threads still copy their project chat. Tests: `exact_data_test.go`. Untested: real nodes and models, Windows and macOS.
