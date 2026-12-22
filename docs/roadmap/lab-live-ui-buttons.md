---
title: Live lab check that clicks every button of a throwaway chat, project and skill
status: Built (this PR); not yet run on the real cluster
size: S
release: 1.5
checks: live.ui-buttons
---
Mark asked on 2026-12-21 for a Playwright pass over every button on the real cluster. The lab stage `uipass` clicks everything with all writes blocked in the browser. This check is the other half: it makes a chat, a project and a skill named after the run, opens each in Chromium and clicks every button, menu item and dialog on it with the writes going through, then deletes them and any copies. A write is only let through when it goes to one of those items and is on a short list in `testing/lab_uipass.py` (`OWN_WRITES`); answering cluster actions, starting tasks, sharing and connecting git stay blocked. Model placement is held at Loaded for the run, so no chat loads a model.

It fails on a script error or a 5xx answer. Refused writes are only printed, because an empty form is refused on purpose. Run it alone with the rows input `lab-live-ui-buttons`.

Not covered: writes to nodes, models, settings and users, which other checks do over the API.
