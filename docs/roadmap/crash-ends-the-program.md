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

- A fault anywhere ends the program at once and the service starts it again. What ended it is kept as `crash-<date>-<time>.txt` in the data
  folder (the newest 3; in Download diagnostics), with every goroutine, and the owner gets a notification after the restart. This also covers
  faults nothing can catch, such as two goroutines writing one map (`debug.SetCrashOutput`).
- A request that fails ends the program too (`crashGuard`), instead of only that request.
- Work that would start again by itself after a restart ends alone, so that one bad item cannot restart the controller for ever: a task's run
  (the task is marked failed) and the indexing of one Artifacts file (the file is marked failed). Both still end the program if the fault left
  the item's lock or one of the two big locks held (`crashSurvived`).
- The brake: after 3 such restarts within 10 minutes, a request that fails ends alone for that run, so a page that fails every time it is asked
  for cannot keep the cluster restarting. The freeze watchdog still restarts a controller whose lock stays held.
- A clean-up step that takes a lock (about 50 deferred calls: 9 shared functions such as `releaseNode` and `endPipeline`, and two dozen function literals) begins by asking whether it runs
  because of a fault, and ends the program if so. `TestCleanupThatLocksChecksForACrash` (`crashcheck_test.go`, built on the lock scan) fails on a
  new one without that line. It follows methods only: a clean-up that locks through a plain function or a callback is not seen.

Reading an uploaded document keeps its own recover (`docextract*.go`): those libraries report a damaged file by panicking, with no lock held.

Not covered: the node side (its launcher or service starts a node again after a crash; its clean-up steps are not checked by the new test); a
clean-up step that waits for something other than a lock (a channel, a wait group) owned by the code that failed.
