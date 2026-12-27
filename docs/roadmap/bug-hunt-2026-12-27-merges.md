---
title: Bug hunt of the merges #1069 to #1095
status: Built (this PR); untested on the real cluster
size: S
manual: Each fix has a unit test in `setup_counts_test.go` that failed before it. By hand, press Load on a node that is answering, restart the controller, keep asking questions for the model that ran before. The new model has to come up.
---
A read of what merged to `dev` from #1069 to #1095, above all where two of the changes meet: loads that outlive a restart
of the controller, pools that keep a model available, the end of a node and of its model servers, SSH commands, the strict
sandbox's network, files of Run command, llama.cpp builds and their timing, plans, links in threads, and the document readers.

**Fixed**

- **After a restart of the controller in the middle of a Load, questions could keep the new model from loading.** Before the
  restart a node that is told to load gets no new questions. The new controller knew of the load (#1081) but went on sending
  questions to the model from before. A node starts a load only when it answers nothing, so on a busy node the load was
  refused in the end. `setupTakesModelLocked` in `pool_serving.go`. A pooled load leaves the model available, as in #1089.
- **In the same time a request for the model being loaded had it loaded a second time on another node, or was refused.** It
  waits now, as for any load under way. `modelStillLoadingLocked` in `load_due.go`.
- **A speed test, a tuning run or a put-back could start on such a node, and it could be put to sleep.** These ask
  `setupOnLocked` now.
- **A node took no questions while Release copied another model to it**, which can take hours. The model that runs there has
  nothing to do with the copy. This is older than these merges.
- **A node could be updated or rolled back while the controller copied a command's files over 1 MB from it** (#1079). The
  restart deleted them there, and the node keeps no other copy. The update waits now, as for a running job.
- **The same files were deleted on the node after 30 minutes, although the copy may take an hour.** A job's folder that is
  being read from counts as in use. This also helps the files of tasks on slow links.

**Found and left**

- After a restart of the controller during a pooled Load, the pool keeper sends that load again at once, and the node begins
  it anew. Waiting for the first one is no gain: a helper that connects again after the restart has the pool loaded once more anyway.
- A Load of the model that already runs, with other settings, is not recognised after a restart of the controller: the
  node's first report names that model as ready, which looks like the end of the load. A busy node can then refuse it.
- **Restart** on the Nodes page does not look for files being copied, as it does not look for running jobs.
- Two restarts of a node by itself at the same moment (an update that goes back, and a restart asked for in the tray) could
  end it with an error instead. The service manager starts it again. The window is far below a second.

**Untested:** the real cluster, Windows, macOS.
