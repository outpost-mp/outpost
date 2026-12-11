---
title: Security audit fixes, 2026-12-10
status: Built (this PR); untested on Windows, macOS and the real cluster
size: S
manual: Unit tests only (security_audit_1210_test.go, exact_data_test.go); the behaviours need a Windows controller or a hostile download server to see
---
Four fixes from the 2026-12-10 audit. (1) Run code that is on by default (`Chat.RunCodeAuto`) runs programs only on a node whose sandbox confines files, for admins too, and a new chat starts with it on only when such a node is online (`codeRunner.auto`, `langs` in `chat_run.go`, `handleNewChat` in `chat.go`); switching Run code on by hand keeps the old rule (any node the owner may use, confined nodes only once the answer holds outside text). (2) The name of a file a program returns is reduced to safe characters before it becomes part of a path (`runFileName`): a backslash is a folder separator when the controller runs on Windows. (3) A model download stops when the server sends more than the size it announced (`downloadAttempt` in `controller_models.go`), so an address cannot fill the controller's disk. (4) A model comparison is read and stopped only by the person who started it (`Compare.Owner` in `compare.go`). Untested: a Windows-hosted controller, real nodes.
