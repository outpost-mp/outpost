---
title: Test commands that say python run on nodes that only have python3
status: Built (this PR)
size: S
release: 1.5
checks: live.project-chat-task
---
Found in live lab runs 9 and 10 (2026-12-12): a task started from a project chat ended "done, tests failing" with the test output `sh: 1: python: not found`. The planner had written `python -m unittest`, and the test node, like most Linux and macOS machines, only has `python3`. `execArgv` in `controller_toolchain.go` now changes the bare word `python` at the start of a command (also after `&&`, `;`, `|` and after `VAR=value` words) to `python3` when the node is not Windows and reports its Python under that name. A path such as `.venv/bin/python` is left alone. Covered by `TestBarePythonBecomesPython3`.

The same runs showed a project chat dropping the project's instructions (it answered "42" where the instructions said to end every answer with a word). The instructions were in the system prompt, but the last thing the model reads is the long list of tasks and files after the owner's message. That list now ends with one line saying the project instructions apply to this answer (`newProjectCtx` in `chat_project.go`), only when the project has instructions. Whether the lab's model follows it is for the next live run to show.
