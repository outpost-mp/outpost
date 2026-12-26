---
title: Small faults from the wide test of 2026-12-26
status: Built (this PR); untested on a real Mac
size: S
manual: Update a node on a Mac or a Linux desktop while its icon shows, and look which file `outpost tray` runs from a few seconds later. Settings, Security: type "lab test" as a proxy and save
---
- **Settings, Security.** A proxy to trust or a browser origin that could not be read was left out while the page said it
  was saved. The save is now refused and says which entry is wrong.
- **The icon stayed on an old version.** `outpost tray` changed to the node's version only when it started, so on a Mac or
  a Linux desktop it ran the old program until the next sign-in. It now changes when the node reports another version.
  Windows still waits for the next sign-in: a new icon cannot start while the old one holds the lock.
- **Lab checks.** A save card is answered by a signed-in person, as the app requires (`Ctx.person`), and `live.edit-code`
  accepts brackets around `len(xs)`.
