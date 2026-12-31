---
title: Mac tray helper stops when its tray does
status: Built (this PR); the helper fix checked by hand on an Apple Silicon Mac, the clean-up on update not yet
size: S
manual: Needs a Mac with a signed-in user; the helper draws a menu bar item
---
On a Mac, each time `outpost tray` was replaced (for example by an update), its menu bar helper (`tray_darwin.js`, run
by `osascript`) stayed behind and kept one processor core busy: JXA returns the length of what was read as the string
`"0"`, so the end of input was never recognised and the read was started again for ever. The helper now ends.

A tray that starts, including the new version a running tray changes to after an update, first ends the helpers that
older versions left behind (`tray_leftovers.go`): only Outpost's own script, run by the same user, whose tray is gone.
So updating the node clears them without a restart, on a Mac where the menu bar icon is running.
