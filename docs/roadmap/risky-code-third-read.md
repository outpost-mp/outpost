---
title: Third read of the risky code
status: Built (this PR); untested on the real cluster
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

Untested on the real cluster, on Windows and on macOS.
