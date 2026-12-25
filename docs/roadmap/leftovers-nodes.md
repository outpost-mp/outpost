---
title: Small faults the reviews left: nodes and install
status: Built (this PR); untested on the real cluster
size: S
manual: Each needs a model server that ends or hangs at an exact moment; unit tests replay those moments with a stand-in server (`node_leftover_test.go`).
---
December's reviews and bug hunts each wrote down faults they found and did not fix. This is the part of them about nodes; the lists they came from now say what is fixed and what stays ([node-design-guards](node-design-guards.md), [node-timing-bugs](node-timing-bugs.md), [bug-hunt-2026-12-25](bug-hunt-2026-12-25.md), [skipped-code-read](skipped-code-read.md), [controller-hangs](controller-hangs.md)).

- **A model server that cannot be started again.** When `llama-server` ended and the start after it failed, the node said nothing and just showed no model. It now reports the load as failed, with the reason (`notStarted` in `node_llama.go`). A load that is still writing its last report says it itself, so the controller no longer hears "failed" and then "ready" for one load.
- **A refused load is not saved for the next start.** A load of the running model with other settings that was refused because a request was being answered was still saved as the one to load when the node starts (`tookEffect`).
- **An Unload right after a failed wake** of an idle-unloaded model was undone: the model was put back as "unloaded for idleness" and loaded again at the next request.
- **Forwarders for pooled memory** stayed open after the chat model's server was given up (three failed restarts, or a start that failed). They are closed.
- **A picture server that never gets ready** is stopped when its 15 minutes are over, instead of holding the GPU memory until the idle check.
- **An embedding, speech, reranking or decision server that died while idle** no longer counts as running, nor its model as in use (`forgetWhenEnded` in `node_embed.go`).
- **Reports kept while the controller is away** had no limit except for job output and results. The 48 MB limit now covers the rest too, oldest first (`nodeMail.add` in `link.go`).
- **A data folder with `%` or `$` in its name** is refused by `outpost install` on Linux, with a message that says to choose another: systemd reads both characters in a service's command line as its own. A folder the installed service already uses, or that already holds a node's or controller's files, is still taken.
- **A stopped try-out asked on.** Found by a test that failed once in CI: after Stop on "try a model on my past questions", a question that was still to come could be sent to the node all the same when the node was free at that moment. Nothing more is asked now (`tryoutOne` in `tryout.go`).

Checked and found fixed already: the embedding server's health check has a time limit.

**Found and left:** when a load is in its speed check and the server crashes and is given up meanwhile, the controller can still hear "failed" and then "ready". A picture server that runs and stops answering gets 30 seconds per picture and is not stopped. A stop for lending memory that lands in the few microseconds after a failed wake can still be undone by it. A `$` in a folder name does not always go wrong in systemd; every one is refused all the same.

**Untested:** the real cluster, Windows, macOS, a real `llama-server`, `sd-server` or pool (the tests use stand-ins); the install check with a real systemd.
