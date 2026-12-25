---
title: Third read of the risky code
status: Built (PR 885 and the PR after it); untested on the real cluster
size: S
manual: Faults of timing between a node and the controller over a bad network; unit tests and the link tests with a real node and controller cover them (`link_third_read_test.go`), no lab check does
---
Faults found by reading the riskiest code once more, each fixed with a test.

## Node links

Found in the review of the reports a node keeps through a lost connection (`cmd/outpost/link.go`):

- A node that was busy with one message from the controller dropped a working connection. Bytes are only seen to arrive when the
  node reads, and deleting a big workspace on a slow disk was done before the next read, so after 35 seconds the node took the link
  for dead. A workspace is now deleted beside the reader, and the time the reader spends on any message no longer counts as
  silence (`handling`, `reading`, `heard` in `link.go`; the reader loop in `node.go`).
- A network cut during a llama.cpp install no longer counts as the build being refused by the node, which ended the trial of that
  build for the whole cluster. The node having gone away is recognised by what the error is, not by its text
  (`nodeRefusedBuild` in `controller_models_pool.go`).
- A report is taken and acted on in one step. A replaced connection could still hold an older report and act on it after the new
  connection had acted on the next one, so an old "loading" could land after "done" (`handleNodeMail` in `controller_nodehub.go`).
- A result that arrives late for a job the controller had given up as lost leaves the job as it is. Whoever waited for it had been
  told "lost" already, and the job then showed as succeeded.
- After a minute offline a node stops keeping its jobs' reports until the next welcome. That is now undone as soon as the welcome is
  read; before, a job that was sent right after the welcome and ended at once could have its result neither kept nor sent
  (`welcomed` in `link.go`).
- The times that tell whether a link is silent are counted by the program, not read off the clock. A clock set forward by more than
  35 seconds caused a needless reconnect, and one set back stopped a dead link from being noticed.
- A llama.cpp install and the start of a pool helper are sent on the connection the node has at that moment, after a node that has
  just come back has sent what it kept, so an old report cannot answer the new request (`installRuntimeTry`, `startHelper`).

Left as they are, with the same gap as the last point (they send on a connection looked up earlier, or do not wait for a node that
is just back): copies between nodes, a release sent to a node, the image runtime install, removing and adopting a model, attaching a
model server, and tool installs.

## One controller per data folder

A second controller started by mistake on a data folder that is in use (another port, a copy started by hand beside the
service) ran beside the first, and its clean-ups at the start removed files the first one was using. The controller now
holds a lock on `controller.lock` in its data folder, as a node holds `node.lock`, and a second one ends with a clear message
before it reads, writes or removes anything (`controller_lock.go`, `LockFile` in `internal/platform`). It is a lock of the
operating system on the open file, so a crash or a power cut leaves nothing that blocks the next start. A start waits up to
20 seconds for the lock, so an update or a restart hands over. On a network folder without file locks the controller starts
anyway and says so in its log.

## Taking turns

A task that waited for a big model also stood in line for the node of a tiny model, which tasks leave out while a bigger one
is there. Its place kept everybody else off that idle node until their calls gave up with "every node was busy". The task now
stands in line only for nodes it can take (`wouldTake` in `tasks_dispatch.go`). A panic while a node computes embeddings lets
go of that node's turn (`embed.go`).

## Updates

- Automatic install updated the controller to a build no node had tried when every node was busy and the first update could
  not start. It now leaves the controller alone until a node has tried the version; and when nodes with the controller's own
  system are connected, until one of those has (`autoInstall` in `controller_ghupdate.go`). A node of that system that
  already runs the version counts, so one node that cannot update does not keep the controller back.
- A first node that was sent the version, tried it and went back by itself, or restarted into it and never came back, did
  not put that version on hold, because it is newer than the controller's own. Every automatic check then sent it to a first
  node again. Both now hold it (`trialFailedLocked`, `runRollout`). A version this controller did not send to that node
  holds nothing, and neither does a node that refused the update before restarting (busy, a broken download, no room).

## Leftovers at the start

The sweep at the start now also removes a task's `artifacts.new` and a project's `.connect` folder that a crash left
(`internal/store/temps.go`). They are told from a running controller's own by their age. (Cut-off release uploads and
downloads were already removed when the releases are loaded.)

## Found and passed on

- A person taken off a shared project could still read and change its files through their old tasks and conversations
  there. Older than these merges; fixed in the access review's PR 886.

## Found and left

- "Ask before risky commands" is a hint, not a control: the list of risky commands is easy to pass (quoting, a script written
  first, PowerShell forms), and the plan's own setup, test, build and preview commands are not asked about at all. Only "ask
  before every command" covers the agent's commands. For the owner to decide.
- Update everything, started by a person, still updates the controller when no node of its own system could try the build.
- On Windows a controller started by hand first runs as the launcher, which reads the key files and may remove a stale
  pin before its child takes the lock.
- A clock set back while the start-up sweep still runs can make a just-made scratch folder look old.
- A rollout is only in memory: a controller restart in the middle leaves the first node on the new version, unchecked.
- On a full disk "revoked" and "removed" are answered while the change is only in memory (the banner says saving fails).
- After ten wrong sign-ins with made-up names from one address, a made-up name is refused at once and a real one is not,
  which tells names apart. `loginDone` is not deferred.
- Sign-ins and invite links made while the clock was far off end at the next restart.
- `nodes.json.bak` keeps a removed node's key until the next save of the node list. **Fixed since:** [leftovers-controller](leftovers-controller.md).
- A hostile node that reads very slowly can hold one controller writer; node settings are sent to nodes one after another.
- A sealed command can leave very many package files and make the node look each one up while it holds its store lock.

Untested on the real cluster, on Windows and on macOS (the lock on Windows and macOS is only compiled).
