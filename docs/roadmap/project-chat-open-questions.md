---
title: Project chat cards after a colon, unrelated messages, and approved plans
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Unit tests (cmd/outpost/project_ask_test.go, project_say_start_test.go); how a real model words its questions needs a model
---
- Lettered choices under a line that ends in a colon get a card when the line asks to choose ("Tell me which you
  want:"), English only. A list of what was done or found does not.
- The project chat's own question card is no longer closed by a message about something else. A typed message counts as
  its answer when it starts like one (yes, no, a letter), is short and comes right after the question, or shares two
  telling words with it. Otherwise the card stays open. A thread's card works as before.
- When a thread answers about a task whose plan the owner approved, the project chat is told so, and no longer says it
  was built without their leave.
