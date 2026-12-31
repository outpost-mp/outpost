---
title: Mac tray helper stops when its tray does
status: Built (this PR); the helper checked by hand on an Apple Silicon Mac, the update path not yet
size: S
manual: Needs a Mac with a signed-in user; the helper draws a menu bar item
---
On a Mac, each time `outpost tray` was replaced (for example by an update), its menu bar helper (`tray_darwin.js`, run
by `osascript`) stayed behind and kept one processor core busy: JXA returns the length of what was read as the string
`"0"`, so the end of input was never recognised and the read was started again for ever. The helper now ends.

A helper left behind by an older version keeps running until that Mac is restarted or the process is ended.
