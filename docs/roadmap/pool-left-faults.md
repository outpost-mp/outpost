---
title: Two pool faults that were found and left, fixed
status: Built (this PR); untested on the real cluster
size: S
stages: pool
manual: With a model running on the main node, block a helper's peer port and load the model with that helper (the model stays), then open the port: within the retry wait the pool loads by itself. Go tests `TestPoolOrders` (its fifth opening) and `TestPoolOfADeletedLibraryModel`
---
Follow-up to pool-rules-in-one-place, which listed seven faults it left.

**Fixed:**

- **A pool behind a firewall stayed down after the firewall was opened**, while another model answered on the main node,
  until a node restarted or a person pressed Load: the controller sees no change when a firewall rule goes. A pool
  whose last try ended with "cannot reach a helper" (`helperUnreached`, noted as `poolGave.Unreached`) is now tried in
  its turn (90 seconds, doubling to an hour). That costs the answering model nothing: the main node looks for its
  helpers before it stops anything. Only for main nodes that do so (those with the feature `hb.pooled`).
- **A pool whose model was deleted from the library, with no copy on the main node, failed once an hour for good**, with
  a line in the controller's log only. It is not tried any more, and the Nodes page says why, once.

**Left, and why:**

- *Replacing a pool that answers by another pool that fails loses the first.* Putting the first one back means loading it
  again by itself after a person asked for something else; a person's last word wins, and the error is shown.
- *A helper's own model is dropped when a pool claims it, also when the pool never forms.* The pool keeps its helpers
  while it is retried, so the model could only come back when the pool ends, long after. Little gain.
- *The last helper of a pool is removed from the cluster.* Loading the model alone could load one that was pooled
  because it does not fit; unloading it would hide the error that is shown now. Removing a node is a person's rare,
  deliberate act.
- *A Load without helpers cut off by a controller restart is only reported.* Chosen so in PR 1036.
- *An Unload swallowed by a node's crash.* The controller cannot tell a model the node loaded again by itself from one
  that was never loaded through it, without a new saved note; the window is milliseconds.
- *A helper that slept for minutes while its program ran on.* When it wakes, its end of the connection refuses the main
  node's next message, llama-server ends, and the pool is loaded again then: one question is lost. Loading every pool
  again after any longer absence of a helper would cost minutes for links that were only cut from the controller.

**Untested:** the real cluster, a real firewall, real llama.cpp, Windows and macOS nodes.
