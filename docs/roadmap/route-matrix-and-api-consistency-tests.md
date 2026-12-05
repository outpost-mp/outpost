---
title: Route permission matrix and API consistency tests
status: Built (this PR); Go tests only, nothing run on the real cluster
size: S
manual: Go tests in CI (route_matrix_test.go, api_consistency_test.go); the lab suite cannot add anything over the API that they do not already walk
---
Fable review job specs J-2 and J-7. `TestEveryAPIRouteNeedsASignIn` calls every `/api/` route signed out and with each scoped token (`chat`, `images`, `mcp`, `run`) and fails unless it answers 401 or 403; the short lists of deliberate exceptions (sign-in, setup, invite links, logout; the two saved-task routes a `run` token may call) are in the test, so a new route cannot ship without its auth wrapper. `TestAPIErrorsAreConsistent` calls every route as the admin with a broken body and an id that does not exist, on a controller loaded like a started one: no panic, no hang, no plain 500, and every error is JSON with an `error` text. It skips routes that stream, restart the controller, install an update or download from the internet (an early draft installed a real release from GitHub, which is why). 502 to 504 are allowed for an unreachable node or web service. Untested: the same walk with a second user's items beyond the existing `TestUsersCannotReachEachOthersItems`.
