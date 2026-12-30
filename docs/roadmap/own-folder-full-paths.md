---
title: Full paths into a task's own work folder in agent commands
status: Built; untested on the real cluster and on Windows
size: S
manual: Covered by unit tests in cmd/outpost/agent_ownpaths_test.go; no lab check, e2e script or stage
---
An agent's `run` command may name the task's own work folder or files in it by full path, with or without quotes, any number of times; the path reaches the file in the copy the command runs in (`cmd/outpost/agent_ownpaths.go`). Other jobs' folders, `..` ways out and all other outside paths are still refused. They also work after a `cd` on Linux and macOS. On a Windows node, or in a command with `$`, backticks, `#`, a here-document, a joined line or a path inside a quoted command line (`sh -c "…"`), the path is made relative, and a command that changes folder before such a path is not run. A path joined to an option (`-I/path`) is left as it is, and lists of paths (`P/a:P/b`) are still refused. A refused job folder is answered with "You are already in the project folder". A real Windows node, a real Mac and a real cluster are untested.
