---
title: Default planner is Auto, and Settings no longer names Claude without a key
status: Built (this PR)
size: S
manual: A label in the Settings page; reading the code covers it (no stable browser script for it)
---
New installs default to the `auto` planner. For existing installs that still hold the old `claude` default, Settings → Defaults and Mine → Defaults show "Automatic (a node)" while no Claude key is saved (`shownPlanner` in `web/settings.js`), matching what task start already did. Saving then stores the planner that is shown.
