---
title: A short live lab run, about 10 minutes
status: Built (this PR)
size: S
release: 1.5
checks: live.read-docx, live.read-pdf, live.read-image, live.edit-json, live.edit-docx, live.edit-xlsx, live.cad-make, live.skill-use-picked, live.recall-chats, live.search, live.project-instructions, live.web-search, live.task-fix, live.user-privacy
---
The owner asked (2026-12-17) why lab runs take an hour. The full live tier sends 59 real requests through chat one after another, and that is the hour. This item is a second, short selection of the same checks: one or two for each feature area (reading a Word file, a PDF and a picture; editing JSON, Word and Excel with Run code; a 3D model; a picked skill; past-chat recall and search; a project's instructions; web search; a task that fixes a failing test; and the plain account's privacy). On the lab cluster these took about 10 minutes together in runs 9 to 15.

Start it like the full run, with the workflow's `tiers` set to `live` and `rows` set to `lab-live-quick`. The checks, the safety holds (placement on Loaded, nothing in Always allow) and the clean-up are the same as in the full run, so it still needs the snapshots first. Use the full run (`rows: lab-live-feature-runs,lab-live-project-checks,lab-live-user-checks,read-apple-iwork`) before a promote or after a change to file readers, Projects or accounts; use the short one to confirm that a build still does the main things.
