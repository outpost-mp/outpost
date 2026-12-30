---
title: Update, pool and model library faults found by the whole-repo read (2026-12-29)
status: Built (this PR); untested on the real cluster and on macOS
size: S
manual: They need two updates at once, a nearly full node, a controller restart during a load or a Mac; unit tests cover each one
---
Eight faults from the read of the whole repository. Each was shown by a failing test first (`update_model_faults_test.go`):

- **Update everything did not look for an update of nodes that somebody else had started.** When the last node of that update was back and
  only its check was left, the controller restarted in the middle of it. It now refuses, as the controller's own **Update** button does, also when that
  update began while Update everything waited for transfers.
- **Update everything and automatic install follow the rollout they started** (`beginRollout` returns it), not whichever is the newest.
  **Rule for new code:** a caller that waits for a rollout keeps that pointer and does not read `c.rollout` again.
- **Making room on a node no longer removes a model of its load settings** (`keptModels` in `reclaimableLocked`): the one that goes back
  after a task or a request borrowed the node, or the main model while its draft model is fetched. A load on a borrowed node that would only fit
  by removing the node's own model now fails for lack of space.
- **Undo of an automatic change is refused while the node still loads a model from before a controller restart.**
- **Turning pooling off leaves a copy to a pool's main node running.** The pool itself is taken apart as before.
- **A model found on the controller's disk is added once** when two requests come together, or a download of that name begins meanwhile.
- **A model removed from a network folder and added again at once keeps its new files**: the old folder is moved aside before its files are deleted
  (`dropRemovedShareFolder`). If the controller stops during that delete, a folder with `~removed~` in its name stays in the network folder and can be deleted by hand.
- **The macOS installer stays inside the home folder** when it writes the menu bar item's files (`writeTrayAgent`), as the Linux one does, and
  the program is copied to `/usr/local/bin` through a new file with a random name on both. An uninstall that cannot remove the menu bar item's file says so and
  still removes the service. The file handling is tested on Linux; nothing of this was run on a Mac.
