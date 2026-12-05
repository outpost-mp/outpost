---
title: Text browser for agent mode (browse tool)
status: Built (this PR); untested on the real cluster and on local models
size: M
manual: Needs a node with Chromium and a local model that calls tools; the driver is tested against a fake and a real Chromium in Go tests
---
Round 2 item (owner asked 2026-12-05 whether agent mode could read a page's HTML instead of using vision; approved "go on both"). Fixer and investigate agents get a `browse` tool: a helper job (`ExecSpec.Self = "browse-driver"`, `exec.self` node feature, allow-list `execSelfAllowed`) runs `outpost browse-driver`, which starts Chromium with `--remote-debugging-pipe`, opens a project file or the preview app on localhost, runs up to 20 click/type/select/key/wait actions and prints numbered page text, console errors and failed requests. Code: `browse_driver.go`, `browse_snapshot.js`, `agent_browse.go`; node side in `node.go`. Not in scope: chat, screenshots to the model, cookies or logins, Windows nodes, pages on the internet. Untested: real local models using it, Chromium from the one-click installer, macOS nodes, nodes in strict sandbox mode (the app address may not be reachable there; file targets are the safe case).
