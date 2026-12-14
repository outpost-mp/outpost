---
title: Waste sweep of 2026-12-14 (dead code removed)
status: Built (this PR); no behaviour change intended
size: S
manual: Removals only, of code with no user anywhere in the repo; the unit tests and the JavaScript checks cover that nothing else referred to it. Not looked at in a browser.
---
A search of the whole repo for waste (code nothing uses, repeated work, repeated test steps), 2026-12-14.

- **CSS rules for 24 classes that no page, script or test uses** are gone from `web/style.css` (old task page, KPI tiles, run pills, old project thread cards and others), with two unused constants in `web/chat.js` and `web/preview.js`. Each class was checked against `web/`, `cmd/outpost/`, `testing/` and `preview/`, including class names built from parts (`s-…`, `gc-…`, `pj-d…` and the like were left alone).

Untested: not looked at in a browser (the removed rules had nothing to match).
