---
title: What counts as the owner's word in a project chat
status: Built (this PR); untested with real models and on the real cluster
size: S
release: 1.0
manual: Seven faults with their own Go tests; no screen changed
---
From the whole-repo read of 2026-12-29 (K1-1, K1-2, K1-3, K1-5, K1-9, S-1, H1-3). Each was shown by a failing test first
(`cmd/outpost/owner_word_test.go`).

- **An edited choice stays a choice.** Editing a message that was a click on a choice, or saving it unchanged, made the
  model's sentence count as typed by the person. So did a script's message (sent with an API token) that a person edited. With *Always allow* it could then merge or start a workflow without a card.
- **The status answer carries the outside mark** when a thread or a task it lists had read text from outside, as the status
  posts do.
- **Answers from what the owner already said** (`project_known.go`) no longer use a card whose question may repeat a page
  the thread had read, a sentence that also speaks of something risky ("Use SQLite and delete the old files"), or the
  instructions of a project that other people can edit or have written in (`Project.InstrOthers`, until the owner changes and saves
  the text in Project settings). Such a sentence still counts against another answer. A line from the instructions or
  the memory is named as that to the thread, not as "the owner already said".
- **An API token cannot give *Always allow*** through `POST /api/me/prefs`, only take it back, as on the card.
- **A chat an agent started over MCP** is outside text when another chat looks it up.

**Notes and memory** (owner's decision, 2026-12-30: "No, only what I typed"; H1-2 of the same read): a clicked choice and an
edited report are a "Report" in the chat's notes and excerpts, and are left out of the messages the memory question reads
(`typedTexts`). **Remember for this project** on a card stays: it saves only what the owner clicks.

Found and left:

- **Remember for this project** is also offered on a card whose question came after outside text. The owner sees and can
  edit the sentence before it is saved; from then on it counts as theirs.
- A chat that a script wrote into with a token is not marked when another chat looks it up; only an agent's chat over MCP is.

- A line an editor wrote before Outpost recorded this (`Project.InstrOthers`) counts as the owner's once nobody else can edit.

- A rule suggested after a failed task that the owner adds with one click, and a drafted text they save, count as theirs.
- The page does not show that somebody else wrote in the instructions, and sends them only when the owner changed them.

Rules for new code: a message a model wrote never gets `ByHand`, also not by a later change of it. Whatever repeats a
thread's or a task's line takes its outside mark along. A setting that skips a card needs the same check as the card's button.
