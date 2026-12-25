---
title: Timing faults in the node
status: Built (this PR); untested on the real cluster
size: M
manual: Each fault needs two things to happen within moments of each other, which no lab check can make happen on demand; unit tests replay each order (`cmd/outpost/node_timing_test.go`)
---
Faults in the node that only show when two things happen in one particular order within moments: found by reading the
code for a model server, a job, an update and a restart side by side, each fixed, each with a test that makes that order
happen on purpose. The tests wait for no time to pass in order to hit a gap. Where the gap is inside one function, the
function stops at a named point and the test lets the other thing happen there (`llamaMgr.at`, a field that is nil
outside tests); where the two steps are separate calls, the test calls them in the bad order.

- **A model server that ends just as it answers "ready"** was written down as ready, and the controller was told the
  model was loaded. When it had ended for lack of memory, nothing corrected that: the node kept saying "ready" with no
  server. The answer now only counts for the server that gave it (`waitReady` in `node_llama.go`).
- **A request at the moment of the idle unload** failed. The request had looked and found nothing to wake, the model was
  unloaded, and the request then counted itself as busy before it tried to wake the model, so its own reload was refused
  with "the model is answering a request" and the controller was told a load had failed. Counting the request and seeing
  that nothing is to be woken are one step now (`takeTurn`). On the vLLM engine the same moment turned the request
  away with "not ready"; it now wakes the model (`vllmMgr.chat`).
- **A cancel right behind its job was lost.** A job only became known to the node when its own goroutine ran, so a
  cancel read before that found nothing and the job ran to its end for nobody: a command for up to its time limit, an
  answer nobody reads. The reader of the connection now makes the job known before it reads the next message
  (`acceptJob`, `cancelJob` in `node.go`).
- **A load that gave way to lending, a new llama.cpp build or an attached server said nothing.** Those stop the model
  server without a ticket of their own, and the node took the load for one replaced by a newer load of the same model,
  which reports for both. The controller waited for the load until its own time limit, with the node's card on
  "loading". Such a stop now counts as the newest request, and the load reports "replaced" (`stopCore`, `loadAsked`).
- **A server started while the node was on its way out** (an update being installed, a restart, a rollback, a removal)
  outlived the process: a load, a job for the embedding, speech, reranking or picture server, or a pool asking for the
  node's memory that arrived after the node had stopped its servers started a new one, which kept its memory and its
  port with no node that knew it. From the moment `stopServers` begins nothing is started (`leavingErr` in
  `node_update.go`, asked by every manager before it starts a program and again in the step that makes the program
  known); the request hears "the node is restarting". If the restart does not happen, the node works again. A load
  that is caught halfway gives way as if replaced: it tries no other settings, and its speed checks write nothing
  down (`errLeavingLoad`). Programs as connectors are refused from the same moment.
- **A second update message cleared the first one's mark.** A request that was refused at once (wrong system, not
  newer) set "updating" back while the first update was still downloading or installing, which let jobs, a rollback or
  a restart in. A refusal now leaves the mark alone. The count of running jobs in the refusal was read without the lock.
  (Both found by the thread that adds tests for nodes and updates.)
- **A server that was started again after a crash and never answered stayed "loading" for good.** Nothing looked at it
  again, and Unload in the tray refuses a model that is loading. After the time a load gets (15 minutes) it is stopped
  and the controller hears why (`watch`, `readyLimit`).
- **A model whose file could not be read for a moment was deleted** (not a fault of timing; passed on by the thread
  that adds tests for nodes and updates). The check before a load deleted the model on any error, not only on wrong
  contents: too many open files or a folder that was away cost many GB, and a model adopted from a folder made by hand
  cannot be fetched again. Now only wrong contents or a missing file delete it (`verifyModel` in `node_verify.go`).
- The whole suite under the race detector showed one data race in the tests themselves: the stand-in for vLLM's
  hardware check was a plain variable that one test set while another test's node read it. It is atomic now.
- `TestServerComesBackAfterAGoodRun` failed once under the race detector (looked into here; another PR that merged meanwhile fixed the test the same way). The node was right: the test looked at
  "ready" between the end of the process and the node noting it.

## Found and left

- A reload after idle unload that fails puts the model back as "unloaded for idleness". An Unload that arrives in the
  moment between the failure and that step is undone by it, so the next request loads the model again. **Fixed since:** [leftovers-nodes](leftovers-nodes.md).
- A model loaded by hand while the node has given its GPU to another program is shown as not ready until the GPU has
  been quiet for five minutes; a request for it is answered all the same. **Stays:** only what is shown; requests are answered.
- A job for the embedding, speech, reranking or decision server is taken while an update downloads and is cut off by
  the restart; the controller then gives it to another node or tries again. **Stays:** the controller gives the job to another node or tries again.
- A node sent the same job id twice while the first still runs would run it twice. The controller does not do that. **Stays:** the controller does not do that.
- A request to lend memory that arrives before a load but is carried out after it (lending requests run one after
  another) stops that load. The load now reports "replaced", but the later request does not win. **Stays:** it needs another order in the line of lending requests, for a case nobody has seen.
- The caches of chats are sealed at an unload by reading the list of slots without the lock that requests in flight use. **Stays:** a chat cache is only a speed-up.
- Not read for timing: the tray's control server, MCP programs on the node, `node_engine.go` (attached servers),
  tuning runs, the peer file server.

Untested on the real cluster, on Windows and on macOS (the tests need a shell script as llama-server and are skipped
on Windows; nothing here is specific to a system).
