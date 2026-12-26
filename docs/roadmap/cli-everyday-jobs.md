---
title: Command line used for everyday jobs
status: Built (this PR); tried on Linux with a test cluster of three nodes, untested on Windows, macOS and the real cluster
size: M
release: 1.6
manual: Windows console and macOS terminal: table width, Ctrl+C while waiting, exec into a pipe that ends early
---
Every `outpost` client command was used for whole jobs (sign in, models, questions, tasks, nodes, reading a failure, scripts,
Ctrl+C, a controller that goes away). What changed:

- **Help.** `outpost help` and `--help` print to stdout and exit with 0 (they exited with 2 and could not be piped into a
  pager). `outpost help task` and `outpost task` show that group only. A mistyped command is named in one line instead of
  the whole help; a bad flag shows the usage line, not every flag. A test holds the help and the commands together.
- **First contact.** The unknown certificate, the missing address and the missing or limited token each say what to do.
- **Tables** fit the terminal; in a pipe names are never cut (a long model name used to end in `…` there too).
- **Failures.** `nodes` and `status` say why a node is in the state `error`; `task get` says what a task waits for and what to
  type. "Not found" exits with 1 everywhere (some commands said 3, the code for connection and token).
- **Waiting** outlasts a controller restart (3 minutes instead of 5 tries), and Ctrl+C says that the work goes on.
- **`exec`** cancels the command on the node when its reader goes away, the terminal closes or it is killed.
- **Names** work for `--planner`, `--project` and `projects get`, where only IDs did.
- Refused now instead of doing something else: `spending --month november` (showed this month), `--lines -5`, `--ctx -4`.

**Everyday jobs the command line cannot do** (ideas, not built): make a backup, resume an interrupted task, change a plan
before approving it, delete a task, make or take apart a pool, remove a model from the library, turn on "Allow commands",
update nodes (a deliberate click in the web UI), save a task, list or continue chats.
