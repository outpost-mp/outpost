---
title: An internal error ends the controller at once, with a report
status: Built (this PR); untested on Windows, macOS and the real cluster
size: M
manual: Needs a fault in Outpost's own code; unit tests start the test binary again with a planted fault (a background model load, plain background work, a request, a task) and check that it ends within seconds with a report, and a test that reads the source holds the rule for clean-up steps.
---
A fault in the controller's own code (a Go panic) could leave it hung or half working instead of ending it. Three ways, all found by reading and
the first reproduced: a background model load that failed while it held the controller's lock waited for ever in its own clean-up (`endPipeline`
takes that lock), so the program neither went on nor ended until the freeze watchdog noticed minutes later; a request that failed was caught
quietly by Go's web server, which went on with whatever lock or half-made change the request left behind (a chat's or task's own lock is not
watched by the watchdog, so that chat or task never moved again); and three places caught a fault and carried on (a task's run, the indexing of
an Artifacts file, the `/load` command), two of them by taking a lock that the failed code might still hold.

The rule now (`cmd/outpost/crash.go`):

- A fault ends the program at once and the service starts it again. What ended it is kept as `crash-<date>-<time>.txt` in the data
  folder (the newest 3; in Download diagnostics), with every goroutine, and the owner gets a notification after the restart. This also covers
  faults nothing can catch, such as two goroutines writing one map (`debug.SetCrashOutput`).
- A request that fails ends the program too (`crashGuard`), instead of only that request.
- Work on one item that somebody gave Outpost ends alone, marked as failed: a task's run (its subtasks are stopped with it), a subtask's
  run (new: it used to end the program) and the indexing of one Artifacts file. All three still end the program if the fault left the item's
  lock or one of the two big locks held (`crashSurvived`). Not every part of a task: the extra best-of copies, a redo by the planner and a
  task's model loads run on their own and still end the program.
- A request that fails ends alone where ending the program would do more harm: on a controller that nothing starts again (one that does not
  run as the `outpost-controller` systemd service: started by hand, or on Windows or macOS), and after 3 crashes within 10 minutes (the
  brake), so a page that fails every time it is asked for cannot keep the cluster restarting. Even there the controller ends if the request
  left a lock held: by the freeze watchdog, or by a clean-up step that waits for that lock.
- After a second crash within an hour, interrupted tasks wait for Resume instead of resuming by themselves, in case one of them is the cause.
- A clean-up step that takes a lock (about 50 deferred calls: 9 shared functions such as `releaseNode` and `endPipeline`, and two dozen function
  literals) first asks whether it runs because of a fault. It then does its work as before and passes the fault on, but if it has not finished
  within a minute it is waiting for something the failed code still holds, and the program ends with a report (`crashAfterCleanup`).
  `TestCleanupThatLocksChecksForACrash` (`crashcheck_test.go`, built on the lock scan) fails on a new one without those lines. It follows
  methods only: a clean-up that locks through a plain function, a callback or a function kept in a field is not seen.

Reading an uploaded document keeps its own recover (`docextract*.go`): those libraries report a damaged file by panicking, with no lock held.

Not covered: the node side (its launcher or service starts a node again after a crash; its clean-up steps are not checked by the new test);
a lock other than the item's own and the two big ones that a task or an indexing run left held (a project's, a chat's) is not noticed;
background work on a controller started by hand still ends it, as before; a subtask that fails in its review, after its files were saved,
is reported as failed and written again.
