---
title: Big results do not hold up the controller, and programs with an IPv6 site start on a busy node
status: Built (this PR); untested on the real cluster
size: S
manual: None; both need a busy machine at the right moment. `TestBigMessageOnASlowLink` and `TestSealedNetworkGoesThroughTheNode` failed now and then because of them
---
Two tests that failed at random showed faults in the app.

- **A job's result was read under the controller's main lock** (`controller_nodehub.go`). While a result of many megabytes was
  read, no page and no other node got through, and neither did the sign of life to the node that sent it, which on a slow
  controller could then take its working connection for a dead one. The result is now read first and the lock taken after.
- **A program that may reach an IPv6 address sometimes did not start** on a busy node, with "cannot assign requested address"
  (`internal/sandbox/sealed_linux.go`). Linux makes a new IPv6 address usable a moment after it is added; the setup now waits
  for that, up to 5 seconds.
