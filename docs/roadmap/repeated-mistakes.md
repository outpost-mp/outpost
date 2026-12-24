---
title: Search for mistakes made more than once
status: Built (this PR); untested on the real cluster, Windows and macOS
size: S
manual: Faults of timing and of rare failures on nodes; unit tests and five source-reading guard tests cover them (`cmd/outpost/pattern_guard_test.go`, `child_wait_unix_test.go`, `agent_parse_tries_test.go`, `internal/sandbox/probe_again_linux_test.go`), no lab check does
---
The reviews and drills of December 2026 fixed many separate faults. On 2026-12-24 the fixes were grouped by the kind of
mistake behind them, and the whole source was searched for other places of the same kind, with small throwaway programs
that read the Go source for the shape of each mistake. Most of the code held up: nine searches, about 370 places looked at,
eight faults fixed.

## The kinds of mistake, and what the search found

| Mistake | Where it was first fixed | Places looked at | Found |
| --- | --- | --- | --- |
| Wait, then delete or replace a file by its name | freeing a stored model | 9 | none new |
| A record looked up under a lock and used after the lock was taken again | connectors | 15 | none: what is written to a removed record is lost with it |
| A look-up that can come back empty, used without asking | connectors | 47 | none |
| A counter that reaches its limit and is never set back | notices for unknown node keys | 11 | 1 |
| An answer worked out once at a bad moment and kept for good | speed checks, held builds | about 40 | 1, and 1 left |
| A program started and waited for with no limit | git | 110 starts | 16 |
| A web request with no time limit | controller hangs | 70 | 1 |
| An error told apart by its words, or made twice | node-away error | 23 and all named errors | 5 |
| A file read with its error dropped, then saved over | damaged data | 50 | 4 |

## Fixed

- **Agent mode gave up at the third cut-off tool call of a whole run.** The tries were meant per step, but the count
  was never set back, so a long piece of work with three hiccups anywhere in it was ended and done again without tools.
  A step that can be read now starts the count again (`cmd/outpost/agent.go`).
- **Installing Chromium's libraries on a node could show as running for good.** `apt-get` was ended at its ten
  minutes, but the wait for its output went on while a helper of apt held the output. The same for unpacking an
  AppImage, for the checks that a llama.cpp or picture server starts at all, and for the questions to systemd before a
  node sleeps. The small tools around them (`ldd`, `apt-cache`, `dpkg-query`, `dpkg -x`, the browser's `--version`)
  had no time limit at all. All have one now, and a limit on the wait for the output (`toolCmd` and `childWaitDelay` in
  `cmd/outpost/child_wait.go`). `apt-get install` writes to a file instead, so that dpkg can finish the package it is in.
- **A downloaded AppImage was started with the node account's whole environment**, tokens and keys included. It now
  gets the environment without them, like every other program Outpost starts.
- **A node that started on a very busy machine ran without parts of the sandbox until it was restarted.** The node
  asks the kernel once what it can do, with helper programs that have ten seconds. When the machine was too busy to
  answer (the time limit, no memory to start the helper, the helper killed), the answer "no" was kept: commands ran
  without a network namespace and a private file tree, or strict mode refused them, and model programs ran without the
  network lock of the "Phoning home" setting. A question that got no answer now counts as "no" for a minute and is then
  asked again, alone, the next time the answer is needed (`internal/sandbox/linux.go`, `netlock_linux.go`).
- **The embedding server's health check had no time limit**: a server that took the connection and said nothing held
  every later request for embeddings on that node.
- **Four places made their own "node went offline" error** instead of returning the one that code asks for, and one
  did the same with "the node stayed busy". Nothing depended on it yet.
- **Four places wrote a file again with only the new part in it when the old one could not be read**: `outpost share
  mount` on a Mac, the command line client's list of trusted controllers, the agent's `append_file`, and the list of
  nodes still waiting for a new certificate (an unreadable list counted as "every node has it", which ended the
  handoff). Each now stops instead.
- A connector program was refused for lack of room on a node whose free space could not be measured
  (`cmd/outpost/node_mcp.go`).

## Tests that catch the next one

`cmd/outpost/pattern_guard_test.go` reads the source and fails for a new place with the shape of an old fault:

- `TestEveryProgramStartHasAWaitLimit`: a program is started with a time limit and `cmd.WaitDelay`, or is listed with
  the reason (servers Outpost supervises, the same program started again, commands a person runs and watches).
- `TestNoWebRequestWithoutATimeLimit`: no `http.Get`, `http.Post`, `http.Head`, `http.PostForm`.
- `TestErrorTextsLookedForAreStillWritten`: words that code looks for in an error's text are still written somewhere,
  or are listed as coming from Go or a library. A reworded message no longer makes a check silently stop matching.
- `TestNamedErrorsAreNotMadeTwice`: the words of a named error appear only where the name is made.
- `TestNoNewFileReadWithItsErrorDropped`: a new `os.ReadFile` whose error is dropped has to be listed with what makes
  it harmless.

## Found and left

- The chat and project chat tool loops (`chat_tools.go`, `projects_chat_tools.go`) also count cut-off tool calls
  over a whole answer. An answer has few rounds, so two tries for all of it is a fair budget, and three open pull
  requests change `chat_tools.go`: not changed.
- A Windows node lists its graphics cards once (`windowsGPUList` in `hw_windows.go`). If the service starts before
  the graphics driver is ready, the node may show no card until it is restarted. Not known to happen; it needs a real
  Windows machine to see and to try a fix.
- A sandbox question that got no answer is asked again only when the answer is next needed (a command, a model
  load, a new connection to the controller), not by a timer. Until then the Nodes page shows the earlier reason for "no
  network lock", and a model that was started without the lock keeps running without it until it is loaded again.
- Deleting a model that Outpost downloaded into a network folder, when the folder could not be moved aside: the check
  "is the name in the library again" and the delete are still two steps, moments apart.
- `PowerShell` and `icacls` on Windows are started without a time limit at a node's start and at a launcher swap.
  Not changed without a Windows machine to try it on.

Untested: the real cluster, Windows, macOS. The time limits on `apt-get`, `dpkg` and the AppImage were tried with a
stand-in program that leaves a helper holding its output, not with a real stuck install.
