---
title: Faults found by a second read of the build of December 29
status: Built (this PR); untested on the real cluster
size: S
release: 1.0
manual: Fourteen small faults with their own Go tests; no screen changed
---
Another model read build 724, and each of its claims was tried with a test before anything was changed.

**Putting files back**

- After a rewind to a request that never finished, steps that never ran showed as done when an earlier request had a
  result, so a retry skipped them.
- Undo wrote over the later work of a task that has been deleted since. The project now remembers which files such a task
  wrote and when (paths and times only, `gone_work` in `project.json`), and the first try is refused, as for a file saved
  by hand. Tasks deleted before this version are not known.
- Picking another version wrote over a file that another task or a person had put back to what it was before, or deleted.

**Commands**

- Quoted text no longer counts as commands: `python3 -c "print(list(zip([1],[2])))"` asked for a node with `zip`.
  What `sh -c "..."` and `"$(...)"` run still counts.
- A plan's setup that failed could end as passed tests, when the test command had `||`, `;` or more than one line. The
  setup's exit code is now looked at by itself. A `set -e` in a project's own setup counts too.
- `npm --prefix web ci`, `git -C sub fetch`, `git submodule update` and the like get the network in the strict sandbox.

**Smaller**

- "Rewrite README.md" allows only the README.md at the top when the project has others, and none when all are in folders.
- A commit that git refused no longer makes Outpost forget that a person had shortened a file.
- Workflow inputs are sent as written: 12345678901234567 lost its last digit, and 3.10 became 3.1.
- Suggested commands leave out the "no test specified" that `npm init` writes, and keep `npm ci` beside the setup for pytest.
- A node that had no namespace or memory left for the sandbox's first look asks again after a minute, not after a restart.
- The note for the fixer names local services such as Docker only where the sandbox closes all of their sockets.
- Found by the checks of this change: on Windows, whose clock moves in steps, a task that joined another task's model
  within one step of its load could lose it.

**Looked at and left:** while a busy node cannot say whether it can build the private file tree, commands run without it
for up to a minute. Refusing them would fail work on machines that are only busy, and most systems that block user
namespaces never have that layer; Landlock holds the files all the same.

Code: `tasks_rewind.go`, `tasks_putback.go`, `toolchain.go`, `controller_toolchain.go`, `tasks_losses.go`, `projects_git.go`,
`projects_workflow_chat.go`, `projects_suggest_commands.go` in `cmd/outpost`, and `internal/sandbox`. Tests:
`build_review_test.go`. Untested: old Windows nodes that run commands with `cmd`, a real strict node, a real pick by a person.
