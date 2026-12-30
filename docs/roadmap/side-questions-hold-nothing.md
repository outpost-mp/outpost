---
title: A side question holds no clear order
status: Built (this PR); untested with real models and on the real cluster since the change
size: S
release: 1.0
manual: Two real project chats are replayed in cmd/outpost/project_side_ask_test.go; how a model words its next question needs a model
---
After [plans-follow-owners-words](plans-follow-owners-words.md), a question that the project chat's model had added by
itself ("Which should change?" about the README) held later clear orders about something else, because the question's
own words said too little to tell what it was about. With messages sent by an API token 6 of 10 tasks in two real chats
waited for that; typed in the web UI it was one, a deletion that waits anyway.

- **A plain order after the question starts** (`ownOrder` in `cmd/outpost/project_open_ask.go`), from the owner or from a
  program with their access: a sentence with a verb that gives work, that names this work and says something the question
  did not.
- **A program still answers nothing for the owner.** "JSON" and "Go ahead" start nothing. Work that names one of the
  question's choices ("JSON or CSV?") waits, whoever put the choice there, and so does work named after something only
  the question has.
- **What a question is about** is read from the question and its choices, and from the answer it ends when those say
  nothing. The title of the project chat, which is its first message, no longer counts.
- **Unchanged:** "before you start, ask me …" waits for the owner's own answer; so do a plan they asked to see first,
  deletions, and work that the model starts on a report while a related question is open.

Limits: English only; an order in another language waits when it shares words with the question. Words decide, not
meaning: a program that settles a question without choices in a long sentence of its own can pass for an order.
