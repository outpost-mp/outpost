---
title: Grouped status post in the project chat
status: Built (this PR); untested with real local models and on the cluster
size: M
release: 1.0
e2e: statuspost.py
---
When threads the project chat briefed, or tasks it started, finish close together, their results are held and posted as one Outpost message once the work settles: 20 s after the first result, then in 20 s steps while other threads or tasks of that project chat are still working, at most 10 minutes; anything that needs the owner posts at once. The message carries a status list written by the controller from the threads' and tasks' own state (`project_status_post.go`, `pjStatusPost` in `web/project.js`): what it covers ("3 threads, 2 tasks"), a summary line ("Nothing needs you right now."), then Needs you, Failed, Done and Still working, one line each (first sentence of the result, or the thread's question) with a link to the thread or task and chips for its pull requests (the task's git export, or PR links in a thread's answer). The model is told the owner sees the list and answers in a sentence or two. Tasks the project chat started now go through the same batch (a lone task still reads as before to the model); tasks a thread started still report to that thread at once. Extends row 76. The 5-step cap on Outpost-written continuations still applies: past it a status post is dropped, as before.
