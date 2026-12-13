---
title: UI bug hunt, Dec 13 (refused saves, phone layout)
status: Built; Chromium and Firefox on the e2e rig with 14 simulated nodes; untested on real phones and Safari
size: S
e2e: refusedsave.py
---
A sweep of every page in light and dark, desktop (1280 and 1440) and phone (390) width, Chromium and Firefox, looking for state lost on a redraw, controls whose look does not match what was saved after an error, overflow, clipping and misaligned controls. Fixed: Settings boxes and cards that save at once kept the refused value when the controller said no (`saveSettings` now reads the saved settings back, keeping fields still waiting in the save bar, `SaveBar.reload`); a chat answer's Try on menu stayed on the picked node after a refused answer and its "chosen for" menu kept the refused kind; the chat's connector and artifact pickers, a task subtask's difficulty and a project member's access did the same; the Try on menu had a double gap before its arrow; the phone Settings search icon sat outside its box; the phone update table broke node names at their hyphens and kept an empty Progress column that pushed the buttons out of view.
