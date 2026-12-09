---
title: Controller heartbeat to an outside monitor
status: Built (this PR); untested against a real monitor
size: S
manual: Needs an outside service; unit tests use a local server
---
Optional address under Settings → Notifications. The controller requests it every 5 minutes (`cmd/outpost/heartbeat.go`) and shows whether the last request worked; saving a new address pings at once. An outside monitor that stops hearing from it can alert when the controller is down, which the controller's own notifications cannot. Off by default (empty).
