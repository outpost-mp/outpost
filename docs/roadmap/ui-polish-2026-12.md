---
title: UI polish pass (page titles, models catalog, node settings table, small fixes)
status: Built (this PR), awaiting Mark's look; untested on the real cluster, real phones, Safari and Firefox
size: M
e2e: browserpass.py, nodesscale.py, embeddings.py
---
A run through every page on the e2e rig with 14 simulated nodes, dark mode. Before and after page: build-shots/ui-polish/index.html in the project files.

- One page-title style: Nodes, Models (new title), Projects, Artifacts, Skills, Scheduled, Spending and Users start with the same 20 px sentence-case title and full-size buttons (`.section-head.page-head`, `docs/DESIGN.md`). Sub-headings keep the small upper-case look.
- Chat's empty page has one quiet grey line above the cards ("Ask a question, or switch to Task for bigger work").
- Models: the Discover catalog shows the ten best rows and a Show all button (page height 4,300 px to about 2,550 px at 1440 wide); a search or filter shows everything. The ▾ half of Add and load on… is blue only on the recommended row. Ready models says "Not loaded" instead of "Loads when asked" / "On demand", which repeated the Keep column.
- Nodes, Settings view: the 14 columns fit a 1440 px window (headers wrap to two lines). Node details: All settings… is a normal button in the button row, not a full-width blue bar.
- Spending: the cap and the electricity estimate sit side by side with headings and even gaps.
- Settings: signed-in browsers read "Firefox on Windows" (the full string is in the tooltip); the first sub-heading under a section title has room.
- Projects shows one New project button when there are none; Users marks your own row "(you)" and offers no Disable or role change on it; New 3D model links to the OpenSCAD install when no node can render; Skills' New skill is a normal button.
