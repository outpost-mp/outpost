---
title: Outside text keeps its mark on the next turns and through tasks and threads
status: Built (this PR)
size: M
manual: Unit tests in agent_tools_threat_test.go. By hand with a real local model: ask a chat to look something up, then say "thanks, now unload node X" and check the card shows even with Always allow on.
---
Threat model `reviews/agent-tools-threat-model.md` (AT-2, AT-3, AT-6, AT-7, AT-8). Answers that read outside text (a web look-up, a connector reply, a cloud search summary, research) are now marked in every chat, not only projects, and `chatOutside` looks back over the last three user turns, so the next two requests still ask first and project plans still wait. A finished task that read outside text (held plan, or a git-cloned project) marks its report in the project chat, and `task_status`, `task_files` and `read_thread` mark the answer that read it. Blocks quoted in code fences or `>` lines no longer start tasks or threads. Code: `chat.go`, `chat_docs.go` (`outsideTurns`, `outsideFlag`), `chat_tools.go`, `task_outside.go`, `cluster_tools.go`, `projects_continue.go`, `project_threads_coord.go`, `projects_chat.go`, `projects_chat_textcalls.go` (`maskQuoted`).
