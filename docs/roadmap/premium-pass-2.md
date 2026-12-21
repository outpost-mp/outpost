---
title: Second premium pass (Models add section, task pane heading, small fixes)
status: Built (this PR); checked on the e2e rig in Chromium only; untested on the real cluster
size: S
e2e: modelupload.py
---
A hands-on walk through every page of the dev build, with the rough spots fixed. **Models:** the four stacked ways to add a model (Discover models, Any model from Hugging Face, Add from a web address, Upload a model) are one section, **Add a model**, with tabs Suggested, Hugging Face, Web address and Upload; only the chosen one is drawn, and **＋ Add model** in the page heading scrolls to it (`web/index.html`, `showModelAddTab` in `web/models.js`; every control keeps its id). **Task beside a chat:** open-as-page and close sit on the task's own heading row instead of a row of their own, and the chat's heading buttons drop their words while a pane is open so the title shows (CSS only, `web/style.css`). **Small fixes:** the chosen skill stays in view while the Skills list scrolls; a new chat's opening line and model card line up with the message box; Usage has a one-pill month picker and a shorter "Cloud tasks" label; "＋ Add a connector" has one marker; Scheduled and Models subtitles are sentences; node details show a range only when lowest and highest differ; a gap above "What would unlock more". Not checked in Firefox or WebKit, or on a real phone.
