---
title: UI polish ideas I1 to I7 (jobs, sidebar, Settings save bar)
status: Built (this PR); untested on the real cluster, Firefox, Safari and real phones
size: M
e2e: nodesscale.py, nodetools.py, userprefs.py, updinterval.py, brand.py, chatsidebar.py
---
Follow-up to [ui-polish-2026-12](ui-polish-2026-12.md); Mark picked all seven on 2026-12-12. Before/after page: build-shots/ui-polish/index.html in the project files.

- I1 Nodes, Recent jobs: housekeeping calls (chat titles, memory notes, summaries, benchmarks, update checks, llama.cpp trial checks) are hidden unless they failed; a **Background** tick box shows them (`renderJobs`, app.js).
- I2 Sidebar: the Nodes badge reads "2 off"; the account row reads "12 of 14 nodes online".
- I3 Nodes summary: **need attention** counts offline nodes, except nodes asleep under Sleep when idle.
- I4 The OpenSCAD install offer on Nodes waits until New 3D model has been opened in that browser (`outpost.cadSeen`).
- I5 Settings: one save bar at the bottom (`SaveBar`, settings.js). Cards keep their Save handlers but the buttons are hidden and clicked from the bar one at a time, with `quietSave` so a reload cannot overwrite cards not saved yet. Switch-only cards (autosave) and fields with their own onchange are left out; API key buttons stay.
- I6 Chat sidebar: date headings (Today, Yesterday, Previous 7 days, Previous 30 days, Older) for finished tasks and idle chats inside each group; working, waiting and failed items stay on top by status.
- I7 The "waits up to 5 minutes" note under the chat box is gone; the waiting line in the answer says it.
