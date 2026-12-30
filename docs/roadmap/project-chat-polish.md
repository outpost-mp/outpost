---
title: Polish pass over the project chat and project settings
status: Built (this PR); walked in Chromium, Firefox and WebKit on the test rig; untested on a real phone, real Safari and the real cluster
size: S
release: 1.0
e2e: projthreads.py, askcards.py, threadfile.py, projsettings.py
---
In a narrow message box (a thread beside the project chat, the project chat beside a thread, a phone) the model button keeps its own width and shares one row with ＋, Dictate and Send, unless files or a skill are attached (`web/style.css`). The thread lines sit closer under the answer that started them. The previous and next thread arrows sit together: they had picked up the look of the step rows in a thread, which share a class name. Every section of Project settings starts at the same height. The README pictures were retaken.
