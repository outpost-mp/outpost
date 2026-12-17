---
title: Project chats repeat the project's instructions after the question
status: Built (this PR)
size: S
release: 1.5
checks: live.project-instructions
---
Live lab runs 9 to 14 (2026-12-12 and 13): the admin's project chat left out a word the project's instructions asked for in every answer. The instructions were in the system prompt, and since `python3-test-commands` the block of tasks and files that follows the question ended with a line saying they apply; the lab's model still dropped them. The admin's prompt held more text between the rules and the question than a plain account's (a saved memory, a longer list of switched-off features). `newProjectCtx` in `chat_project.go` now repeats the instructions themselves (up to 3,000 characters) at the end of that block, so they are the last thing the model reads. A project without instructions is unchanged. Whether this is enough for the lab's model is for the next live run to show; the cause was reasoned from two runs, not proven.

The lab check `live.recall-memory` now deletes its test memory as soon as it has its answer. It used to stay until the end of the stage and rode along in every later chat of the admin.
