---
title: Tasks install packages for their tests
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Prompt wording and a network-rule addition; needs a real planner model and a node with python3-venv to see it work end to end.
---
The sandbox already opened the network for commands that name an installer (basic mode always, strict mode per command) and gave each task its own pip, npm and Go cache that is deleted when the task ends. What was missing was telling the planner. The plan prompt (`tasks_plan.go`) now says third-party packages are allowed when tests need them, listed in `requirements.txt` or `package.json`, and installed by `setup_command`, with the Python recipe `python3 -m venv .venv && .venv/bin/pip install -r requirements.txt` (the sandbox cannot write to the system Python or use sudo). The fix prompt (`tasks_fix.go`) tells the fixer to add a missing module to the requirements file. `uv pip|sync|add` joins the installer words that open the network (`internal/sandbox/policy.go`). Docs: "Packages the tests need" in `docs/using-tasks.md`. Not changed: no sandbox rule was loosened, the per-task cache and package store are as before (pip and Cargo packages are not kept in the store).
