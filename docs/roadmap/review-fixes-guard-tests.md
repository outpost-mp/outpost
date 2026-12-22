---
title: Line-by-line review fixes: tests that could not fail, and racy tests
status: Built (this PR); test code only
size: S
manual: These are the unit tests themselves; each was shown to fail by breaking the code it guards, or run under the race detector. Nothing to check on the cluster.
---
Fixes from the line-by-line code review, Go tests (`cmd/outpost/*_test.go`). No behaviour changes; the one product edit is in `flushThreadReports`, which now reads its two waiting times under the lock it already takes.

- **GA-1:** `TestLocalOnlyNetKeepsDeny` ran with local-only mode off, where the rule decides nothing. It now turns the mode on, and also checks that "allow" becomes the mode's default.
- **GA-2:** chat tests waited 1 to 3 seconds in their own loops. They now wait up to 30 seconds like `waitChatIdle`, and fail with a message instead of a panic or a hang when the wait runs out (`waitChatQuestion`).
- **GB-1:** the doc route check passed any route whose first segment exists. `TestDocsRoutesExist` now compares the whole route, parameter names aside, with the patterns in the Go source that is not a test (`docRouteServed`; `TestDocsRouteCheckSeesAGoneRoute`).
- **GB-2:** the exec-node guard saw only `execNodes()`. It now also sees `execNodesSplit()` and `execNodesFor(nil)`, and names allowed callers by file and function (`TestExecNodesGuardSeesEverySpelling`).
- **GC-3:** the vLLM bad-model-name check was asserted with `&&`; the test now reads the refusal text itself.
- **GD-1:** the "member must not see the owner's tasks" check was joined with `&&` and could not see a leak.
- **GD-2:** `TestCopyFromPeersNeedsHashes` had no usable source node, so the hash rule decided nothing. It now has one and counts the transfer tokens sent.
- **GD-3, GD-4, GD-5:** thread report tests set the waiting times under the batch lock (`setThreadReportTimes`), drop their waiting reports when they end, so no timer fires 20 seconds later into a removed temp folder (`dropThreadReportsAtCleanup`), and `TestStatusPostHoldsWhileWorking` has no wall-clock upper bounds.
- **GE-1:** the list of routes a plain user can reach is now complete (`cmd/outpost/testdata/user_routes.txt`, 182 routes) and compared both ways, so a new route under an owned item fails `TestRouteScopeIsClassifiedAndFailsClosed` until its line is added on purpose. The "must be admin-only" list also fails for a route that no longer exists.
- **GE-2:** the rerun and auto-resume tests stop their task goroutines and delayed saves before the temp folder is removed.
- **GE-3:** the workflow guards read `*.yaml` as well as `*.yml`, check pinning in `.gitea/workflows` too, see `secrets['NAME']`, `toJSON(secrets)` and `secrets: inherit`, split jobs whose names have digits or underscores, and check the promote environment on the job that reads the token (`TestWorkflowGuardsSeeEveryForm`).

Left for the owner, found while completing the route list: a plain user's own task can load and unload models on nodes through `POST /api/tasks/{id}/approve` with automatic models, and `POST /api/tasks/{id}/shares` makes a public link. Both are as documented; neither has an admin switch.
