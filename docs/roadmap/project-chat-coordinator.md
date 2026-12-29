---
title: The project chat coordinates its threads
status: Built (this PR); untested with real models and on the real cluster
size: L
release: 1.0
e2e: askcards.py, projthreads.py, statuspost.py, projresearch.py, routedecide.py
---
The project's main chat is where the person talks; the work happens in threads beside it. **All work gets a thread**: tasks and research from the project chat start one too (`cmd/outpost/project_work.go`), and their results come back as a short summary. **The person's words are passed on as written**, with their files; the project chat's notes stand apart and folded (`project_forward.go`, `ChatMsg.Fwd` and `Coord`). What the person writes in a thread is answered there, and the project chat sees it in its thread list at its next turn without a model call. **Question cards** (`project_ask.go`, `web/askcard.js`): a task's questions, a working agent's question, a plan to approve, and a thread's answer that ends with a question and lettered choices are answered in the project chat. Whether a card is answered is read from the task or thread when the chat is opened, so it closes wherever the answer was given. A clicked choice was written by a model, so it never counts as the person's own order for an "always allow", and an address in it is not theirs. **One grouped post** for several threads: the controller writes states, links and "The tests were not run.", the model only a line for each (`foldReport`). **Resolve** for threads, a **New** line, one page at a time on a phone with a line that says what is working. A thread whose answer failed is tried once more before the person is told (`retryThread`), a new thread is told what others work on (`workingBeside`), and the same research is not started twice from its own report.

**Help before asking** (`project_known.go`, second PR). A thread's question is answered by the project chat when the person had already said the answer. The controller picks the sentences: the person's own plain statements in the project chat, in that thread, on earlier cards, in the instructions or the project's memory, that name exactly one of the choices, with nothing they said that points another way. A model is asked only whether that sentence is about this question and whether anything is at risk; its words never reach the thread. Never answered: plans, anything about money, deleting, merging, publishing, permissions, installing or workflows (a word list, wide on purpose), work that read text from outside, questions that are not in English, and a third question in a row. The project chat posts the card with the sentence it used and **Change**. **Decisions into memory**: an answered card offers **Remember for this project** with an editable sentence; nothing is saved without the click.

Compared with a written set of coordinator rules (2026-12-29), these are left for later pull requests:

- **Catch-up post.** Outpost does not know when the person is away, so updates are posted as they come, with the New line above them. One post on return needs a sign of presence for each person.
- **Same files at the same time.** Tasks of a project run one after the other unless it uses a branch for each task; then only the guidance keeps two of them off the same files. The plans name their files, so the controller could hold the second.
- **File view beside a thread**, previous and next thread, and pinned threads.

Untested: real local models and Claude writing the choices and the lines; Safari; a real phone.
