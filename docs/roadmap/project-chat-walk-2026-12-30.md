---
title: Project cards, Regenerate and deleted threads in the project chat
status: Built (this PR); walked in Chromium, Firefox and WebKit on the test rig; untested with real models, on a real phone, in real Safari and on the real cluster
size: S
release: 1.0
e2e: askcards.py, waitmark.py
---
The card of a project on the Projects page counts what its Threads pane lists, threads as well as tasks, so a thread that ended on a question shows as "needs you" (`cmd/outpost/projects_counts.go`). Regenerate on a project chat answer starts and sends nothing when the earlier answer already started threads or tasks: the new version shows those, with a line that says so (`cmd/outpost/project_regen.go`). Once the chat has gone on, such an older answer has no Regenerate or Try on, which would fold the threads' reports away. A link to a deleted thread lands in the project chat and says it was deleted, instead of an empty new chat. A narrow project chat message box stays one row from 270 px.
