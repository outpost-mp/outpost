---
title: Model library table fits, keeps its scroll, resizable columns, Store all on controller
status: Built; untested on the real cluster and in Firefox
size: S
manual: A layout fix checked by eye in the e2e rig (screenshots in the PR); Firefox and real network folders were not run
---
The Models page library table no longer jumps back to the left when a ⋯ menu opens or a download's progress redraws it:
`setHTML` keeps each table's sideways scroll and any `details[data-keep]` open across redraws (`swapHTML` in `web/app.js`), and
a menu in a table that scrolls sideways is placed with `position: fixed` instead of switching the table to `overflow: visible`.
The table fits desktop widths: row buttons stack with the main Load on top, one holder shows its name and two or more a chip,
and Stored shows a network folder's name over a quieter "network folder" line. Columns of a table with `data-resize` can be
dragged wider or narrower, kept per browser in localStorage (double-click resets); only the model library uses it so far.
"Store all on controller" stores every nodes-download model at once (one `POST /api/models/{name}/store` each), and
`/api/models` now returns `download_share` so the confirm can say where they go. A download row in a network folder says
"downloading to network folder".
Discover models rows have a Store on controller button beside Add and load on… (and beside Load on… for a library model that nodes download), Mark's ask of 2026-12-13.
