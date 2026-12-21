---
title: Esc closes a thread in the side pane; Draft from the files test
status: Built (this PR); Firefox and Safari not run
size: S
release: 1.5
e2e: chatpane.py, projdraft.py, updinterval.py
---
When a project thread opened in the side pane, its message box took the focus and an Esc typed there stayed inside the frame, so the pane did not go back to the Threads list. The embedded page now tells the page around it about an Esc nobody handled (`embedTell({esc: true})` in `web/app.js`), and the project page goes back (`web/project.js`, message handler). `chatpane.py` covers it. New `projdraft.py` covers "Draft from the files" in a project's settings (no files, then a README and go.mod; the stub planner in `mock_claude.py` answers). `updinterval.py` now waits for the Settings save bar's reload to finish before the second change: the reload overwrote the change and hid the bar, the once-seen Firefox failure; not reproduced in Chromium in 9 runs, and Firefox could not be installed here, so that cause is the code reading, not an observed failure.
