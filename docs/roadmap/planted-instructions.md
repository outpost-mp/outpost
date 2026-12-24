---
title: Planted instructions in what chats read
status: Built (this PR); untested on the real cluster and with large local models
size: M
e2e: inject.py
---
Chats read text other people wrote (web pages, connector replies, the output of commands on other machines, files somebody sent), and a line in it can be addressed to the model. Outpost already asked first, or refused, in an answer that read outside text. This item tests that with a model that obeys every planted line, and closes what the test found. The rule and the full table are in `docs/threat-model.md` section 9.

- **The drill.** `cmd/outpost/inject_drill_test.go` plants a harmless line (`DRILL>> tool {json}`) in six kinds of text (typed by the person as the control, an attached file, a web page, a connector's reply, SSH output, a web API's reply) for nine ways out (the page tool, a connector's fetch and send tools on Always, an SSH command, a web API write and read, unloading a model and starting a task with Always allow on, saving a skill), 54 cases. `testing/e2e/inject.py` runs three of them on the rig, where the stand-in model (`drill_turn` in `fake_llama_server.py`) does the same.
- **Carried text.** A message with an attached document or picture, passages from Artifacts, and project files read by the project tools set a second mark (`ChatMessage.carried`, `webStats.carried`, `projectReads.carried`). It leaves cards and Always allow alone and closes the quiet ways out: `read_page` opens only an address the person wrote, one in the document, or one from this answer's search, and connector calls follow the two rules below.
- **Connectors** (`connectorTools.run`). A call with a web address nobody gave (not the person, not a result of this answer word for word: `clusterTools.madeUpAddress`) asks once the answer holds outside or carried text, whatever Always says. A tool not marked read-only asks in a conversation with carried text.
- **Project chat.** A cloned project's file read by the read tools now also limits the page tool of the same answer.
- **Memory suggestions.** None from an answer that read outside text; only typed text counts as the person's words.
- **Search queries** from an answer with outside or carried text are cut to 200 characters.

Not changed, listed as accepted in the threat model: Always allow still works with an attached file; a project conversation starts tasks from its own files; Run code with the network opened by hand; the commands of a task that read outside text.

Untested: large local models, text inside pictures read by a vision model, real connectors, the real cluster.
