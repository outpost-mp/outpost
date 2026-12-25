---
title: Waits on the controller that never ended
status: Built (this PR); untested on the real cluster
size: M
manual: Each needs something to stay away for good (a node's report, a reader, a program's helper), which no lab check makes happen on demand; unit tests replay each (`cmd/outpost/controller_hangs_test.go`, `controller_hangs_unix_test.go`) and `TestNoWaitingUnderLock` guards the rule
---
Every place the controller waits (locks, channels, node replies, web requests, programs it starts, queues) was gone
through with one question: what if the thing it waits for never comes, and what is held up meanwhile. Most waits had a
limit already. These did not; each is fixed, with a test that replays it and fails without the fix.

- **A job the node never reports.** A job's time limit was only kept by the node. A node that went on sending
  heartbeats while its program for one job hung where the limit does not reach (or that lost track of the job) left
  the controller waiting for good: a task until somebody pressed Stop, an Artifacts folder on "indexing" with that
  node's turn for embeddings taken, a speed check with the node held back from everything else until a restart. The
  sweeper that already ends the jobs of a node that is away now also ends a job whose report has not come 10 minutes
  after its limit: it is marked lost (so tasks try again as for a dropped node), and the node is told to stop it
  (`jobDueAfter`, `sweepOverdueJobsLocked` in `cmd/outpost/controller_jobs.go`). A report that comes later changes
  nothing.
- **A reader that stops reading.** The web server has no time limit for writing, because a model file or a stream may
  take hours. An answer to a reader that stays connected but reads nothing (a node whose own disk hangs in the middle
  of a model copy, a download paused in a browser, a frozen tab) was written for good. For a file sent to a node the
  count that a controller update waits for never went back, so **Update controller** waited until somebody pressed
  Restart now, and the automatic install skipped the controller at every check. Every piece of an answer (64 KB) now
  has ten minutes to be handed to the connection; then the write fails and the handler returns. The limit is only set
  while a piece is written, so a quiet stream is left alone, over HTTP/1 and HTTP/2 (`dropStuckReaders` in
  `cmd/outpost/http_stuck.go`). A browser that is frozen as a whole takes nothing on its connection, where the limit
  of one HTTP/2 stream cannot end the write; the connection has the same limit (`limitStuckWrites`). Ten minutes and
  not less, because a write that waits for a full connection goes on only when a good part of what the system keeps
  for it has gone out (over a megabyte at worst): with a minute and a half a reader at 10 KB/s that never stopped was
  cut. A reader slower than a few KB/s on a connection with a big buffer can still be cut.
- **A git push or clone that outlived its 10 minutes.** git talks to the server through a helper (git-remote-https,
  ssh) that holds git's output too. At the limit only git was ended, and the wait for its output went on for as long
  as a silent server kept the helper. The task that had just finished kept its project's place, so later tasks there
  stayed "queued", and saving or connecting the project answered "busy". The whole process group is ended now and the
  output is given up five seconds later (`git` in `cmd/outpost/projects_git.go`). The PDF reader's child, the tool
  version check and the self-check of a new program file got the same limit on their output.
- **Two calls paused at the spending cap, one Resume.** A subtask being done again by the planner beside the task's
  own run can leave two model calls of one task waiting at its cap. Resume woke one; the other waited on with the task
  shown as running, and the task kept its project's place until Stop. A woken call now passes the Resume on to the
  calls that were waiting when it came, and not to one that pauses again because the cap is still too low
  (`passResume` in `cmd/outpost/tasks_calls.go`). The task stays "paused" for as long as any of its calls waits:
  when the call that went on wrote "running" over a call that had paused again, the next Resume was refused as "not
  paused" and that call slept on.

The review of the finished diff (a fresh Opus reader) found the last point, the frozen browser on HTTP/2 and the
limit that was too short for slow readers; each has its test now.

## The guard

`TestNoWaitingUnderLock` (`cmd/outpost/blockcheck_test.go`) reads the package's source beside `TestLockOrder` and
fails when a function that holds one of the controller's locks (the main lock, a task's, a chat's, a project's, the
Artifacts lock, the line for nodes, the accounts) waits for something outside the program, itself or through any
method it calls: a write to a node, a web request, a program, a sleep, a channel, a select with no default, a big
answer to a browser. On today's code it finds nothing that is not on its two short lists of looked-at cases. It
reads source without types, so a pass is not proof; `TestNoWaitingUnderLockSeesWaits` holds what it must see.

## Found and left

- A node that is stuck on one kind of work gets the same subtask again after each give-up when no other node can take
  it: every round costs the time limit and ten minutes, and uses up none of the subtask's tries. **Stays:** it needs a rule for when a node counts as stuck on a kind of work.
- **A question to the person keeps the node.** An agent step that asks something (or asks before a risky command)
  keeps its node's turn, and its task's place in the project, until somebody answers, with no limit. On a cluster
  with one node everybody else's chats give up after five minutes with "every node was busy". Giving the node back
  while the question is open means taking it again afterwards in the code that takes turns, where a mistake gives a
  turn back twice; and whether a task that waits for its person should let others go first is the owner's call. **Stays:** the owner's call.
- A task paused at its spending cap or waiting for an answer keeps its project's place; the tasks queued behind it
  say "another task is working", not that it waits for a person. **Fixed since** in words only (the queued task now says that the one ahead may need its person; it still keeps the place): [leftovers-controller](leftovers-controller.md).
- A body that a browser or node sends to the controller and stops sending, still connected, is read without a limit
  (a release upload then counts as a transfer for good; model uploads have their own limit). **Fixed since** for release uploads and for model uploads, which had no limit of their own after all: [leftovers-controller](leftovers-controller.md).
- On the node, the embedding server's health check (`node_embed.go`) asks with no time limit while it holds the lock
  for embedding calls. The controller now gives such a job up; the node stays stuck on it until it is restarted. **Was fixed already** when this list was checked on 2026-12-25: the check has had a 5 second limit since the pattern search ([repeated-mistakes](repeated-mistakes.md)).
- Automatic tool installs for a task take one lock for up to five minutes per node; a second task waiting for it does
  not react to Stop until it has the lock. **Stays:** five minutes at most.
- A search in a chat with Artifacts embeds the question with the chat's 35-minute limit only. **Stays:** it ends with the chat's own limit.
- A project chat that is busy for more than six minutes loses the report of a task that finished meanwhile (it is
  only written to the log). **Fixed since** (it tries for two hours): [leftovers-controller](leftovers-controller.md).
- A panic inside a web request is caught by the server, and a mark the request had set by hand (a chat's "answering")
  then stays until a restart. No input that causes one was found. **Stays:** no input that causes one is known.

Untested on the real cluster, on Windows (ending git's whole group there is not done; the five seconds for its
output are) and on macOS.
