---
title: Set up a schedule from the project chat
status: Built (this PR); untested with real models and on the real cluster
size: M
release: 1.0
manual: Covered by cmd/outpost/project_schedule_test.go and testing/e2e/schedchat.py
---
Asking a project chat for repeating work ("check the dependencies every Monday at 9") puts a card under the answer with
the request and the times. **Save schedule** (the signed-in owner of the chat only, never an API token) saves a saved
task with a schedule in that project; it plans and runs on nodes like any schedule, and is changed on the Scheduled
page. Outpost reads the times itself and refuses what it cannot run exactly ("every other Monday"). Links in a request a
model wrote are opened at planning only if the person gave them. Code: `project_schedule.go`, `web/schedcard.js`.
Left out: changing or removing a schedule by asking in words.
