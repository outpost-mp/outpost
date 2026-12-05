---
title: Waiting marker in the Threads pane
status: Built (this PR); untested on the real cluster
size: S
e2e: waitmark.py
---
A thread of a project that waits on the owner (its last answer ends with a question, or a task it started needs them, the rule `threadStateLocked` already used for the project chat) gets `"waiting": true` in `GET /api/chats?project=<id>` (`markWaitingThreads`). The Threads pane then shows the existing amber "needs you" icon and the line "Waiting on you" instead of the message count. Mockup with built screenshots: build-shots/waiting-marker/index.html. Go test `TestListChatsMarksWaitingThreads`; the e2e script edits the list response because the stub model never asks a question.
