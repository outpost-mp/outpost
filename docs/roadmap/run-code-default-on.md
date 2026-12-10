---
title: Run code starts on in new chats
status: Built (this PR); untested with real local models and nodes
size: S
e2e: runcode.py
---
Mark said yes to turning Run code on automatically (follow-up to `chat-exact-data`). A new plain chat now starts with Run code on when the owner has an online node that allows commands (`handleNewChat` in `chat.go`; the request's `run_code` is optional and an explicit true or false wins; project conversations, threads and typed commands are unchanged). `Chat.RunCodeAuto` marks the default so a missing node or a model too small for tools says nothing (`answerWithRun`, `chat_run.go`); turning the switch yourself clears it (`handleChatRunCode`). Branch copies the flag. The switch in `web/chat.js` shows on for a new chat with an exec node and sends `run_code` only once touched. Safety: once an answer holds web text, `run_code` only runs on a node whose sandbox confines files (`confinedNodes`), for every chat. Try-out replays now skip chats where a program ran, not every chat with Run code on (`tryout.go`). The e2e fake llama server only scripts run_code for the runcode.py prompt. Tests: `exact_data_test.go`. Untested: real local models, Windows and macOS nodes, whether the extra tool prompt slows short chats on a slow node.
