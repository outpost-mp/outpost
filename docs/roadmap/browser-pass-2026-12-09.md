---
title: Browser pass of every page, and the fixes it found
status: Built (this PR); checked in Chromium on the e2e rig only
size: S
e2e: browserpass.py, browserpass_new.py
---
A full pass of the web UI in a real browser (Chromium on the rig) in dark, light and phone width, including the changes of 2026-12-09 that had only been unit tested: the folded answer line, the queued message kept over a reload, the first-task load progress, the MoE option, the llama.cpp line, the sleep line, the Web search card, and the plan cards. `browserpass.py` opens every page and Settings section and reports script errors and sideways overflow; `browserpass_new.py` edits the state in the browser to reach the newer states. Fixes: a sleeping node reads "Asleep since ..." in the Nodes list instead of "Last seen"; on a phone the Settings search box no longer covers the top bar and tab strip, and the strip scrolls to the open section. The fake llama-server gained a slow-answer trigger ("slow write test"). Untested: Safari, Firefox, and real Windows or Mac browsers.
