---
title: Outpost during an internet outage
status: Built (this PR); untested on the real cluster, Windows and macOS
size: M
manual: The outages need a private network with its own name server and a fake internet; unit tests in net_outage_test.go cover each fix, and the walk was done by hand in five kinds of outage
---
A cluster that is set up was walked through with the internet gone in five ways: names not found, name server silent, connections refused, connections hanging, and servers that take the connection and never answer. Starting, joining, chat, Artifacts, copying models and backups worked; the rest is fixed here. This is about an outage with *Local-only mode* off.

- **Loading a model on disk does not wait each time.** Every load asked GitHub for the llama.cpp releases, for up to 30 seconds. A failed look-up is now remembered for 3 minutes, and connections are given up after 10 seconds (`latestReleases`, `controller_runtime.go`; `internal/netguard`).
- **A node keeps its llama.cpp.** A failed look-up could count against the CUDA or Metal build, so a node changed to a CPU build. Now it stays on what it runs, never on whatever other build the controller happens to hold, and a pool uses the build all its members run (`installRuntimeTry`, `poolBuildHere`, `controller_models_pool.go`).
- **Things go on by themselves.** Models that could not be looked up or downloaded start again once their server answers (one small request a minute decides that; the wait between tries grows to 30 minutes), notifications that never left are sent late (not those that timed out: they may have arrived), and the update and vLLM checks run again after 15 minutes (`net_retry.go`, `controller_ghupdate.go`, `controller_vllm.go`).
- **A connection lost halfway through a look-up counts too.** The model was marked as failed for good, with "gave an answer Outpost cannot read", or "pick another repo" for a vLLM model (`hfTree`, `hfFolderConfig`; found by the bug hunt of Dec 23).
- **Messages name the service.** "GitHub could not be reached (there was no answer)" replaces a Go error with advice to check the spelling or the port (`plainOutside`, `explain.go`). Web search says at once that no search service can be reached (`websearch.go`).
- **Tools the controller already has can be installed on another node** (Go, Chromium) while their download site is away.
- `netguard.Unreachable` is the one test for "the other side was not reached"; an HTTP error, a cancelled request and local-only mode are not that. A gateway error from an HTTP proxy is.

Not changed: a Claude planner tries six times (about two minutes when connections hang), and a package manager that a task runs has its own time limits.
