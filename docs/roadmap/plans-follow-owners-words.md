---
title: Plans follow the owner's own words
status: Built (this PR); untested with real models and on the real cluster
size: M
release: 1.0
manual: Unit tests with stub planners (cmd/outpost/project_owner_words_test.go, project_open_ask_test.go); how a real model takes the words needs a model
---
A project chat on the real cluster changed the README after "Don't change the README", because the chat's model left the
sentence out of the request and the planner never saw it. Faults of that run and the one after it:

- **The planner gets the owner's messages** that led to the task, word for word and marked as theirs
  (`cmd/outpost/project_owner_words.go`). Workers and fix rounds get only the sentences that set a limit.
- **A plan against those words** (`project_owner_limits.go`: "don't change", "leave … as it is", "don't delete … yet")
  goes back to the planner once and then waits, naming the file and the sentence. A limit counts for the owner's last 12
  messages, until they order that change themselves.
- **Deletes nobody asked for** go back once too. A plan that deletes always names the files; it says so when the owner
  did not name them.
- **A second task that only says the first was started** is left out, and so is the same request twice.
- **Blocks written as tool calls** (`<function=start task]`) are read; one that cannot be read gets the usual line
  above the answer (`action_blocks_mixed.go`).
- **The status list says** when a file was changed that the owner had said to leave alone, and the project chat's model
  is told which files a thread's tasks wrote.
- **No work on an answer the owner never gave** (`project_open_ask.go`). A model wrote "The thread got your answer: JSON"
  and built it. A task is now planned but waits, with the open question as the reason, when the owner said to ask them
  first and answered nothing since; when it is started on a report or on the project chat's own word while a related
  question is open; and when a plan they asked to see first still waits (until that plan is settled: [finished-plans-hold-nothing](finished-plans-hold-nothing.md)). The answer that started it says so on top. The
  project chat's own message to a thread is marked as no answer, and no longer ends "plan it, don't build it yet";
  "Go ahead" after it does. A question about other work (no telling word in common) holds nothing, nor does a side question hold a plain order that came after it ([side-questions-hold-nothing](side-questions-hold-nothing.md)). Like a plan that waits
  for a click, such a plan is approved in the web UI only, not by an API token, an MCP client or a notification link.

What counts as the owner's word did not change ([owners-word](owners-word.md)): these words only add reasons to wait. They
are read from the chat when needed, not saved with the task; they add no link to read and allow no rewrite. Clicked
choices and outside text are left out. A message that a program sent with the owner's token can set a limit, never take
one back, and is no answer to a question.

Limits: English only; the file must be named; "don't change the function names in stats.py" is left to the planner. What a
command writes is not checked. A task's own follow-up messages are seen by the planner but not compared.
