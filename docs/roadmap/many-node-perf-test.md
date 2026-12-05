---
title: Controller under many nodes (perf test)
status: Built (this PR); runs nightly in the e2e workflow
size: S
manual: A Go test with the perf tag (cmd/outpost/perf_nodes_test.go), nothing for the lab to check
---
Fable review job J-6. `TestControllerUnderManyNodes` (build tag `perf`, run nightly by `.github/workflows/e2e.yml`, by hand with `go test -tags perf ./cmd/outpost -run TestControllerUnderManyNodes -v`) starts a controller with 10, 25 and 50 simulated nodes that each send a heartbeat every second while five clients read the state view as JSON for eight seconds. It fails at 50 nodes if the p95 read takes 150 ms or more, if the heap grows by 50 MB, or if goroutines are left once the nodes stop. First numbers on a small cloud machine: p95 under 1 ms at 50 nodes, heap growth under 100 KB, no goroutine growth. The nodes carry no models, tasks or chats, so this measures the node and heartbeat path only; the real cluster, real node messages and the state stream's per-user lists are untested.
