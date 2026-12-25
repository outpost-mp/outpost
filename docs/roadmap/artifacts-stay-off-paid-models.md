---
title: Artifacts are kept from paid models in second opinions and in Ask
status: Built; tested with stub models, untested on the real cluster
size: S
release: 1.0
manual: Go tests cover both refusals; the two lines on screen need a paid key and a project with uploaded files
---
Artifacts are never sent to Claude or OpenRouter. Searched passages were already held back; two ways round that are closed:

- **Second opinions:** a paid advisor is refused when the chat up to that answer used Artifacts, that is searched passages or a file opened from a project's Artifacts (`usedArtifacts`, `chat_opinion.go`). The button says so and a click shows the reason. The rule goes with the question (`adviceAsk.nodesOnly`), so an advisor changed to a paid one meanwhile is refused too. An advisor on a node works as before.
- **A project's Ask:** `list_artifacts` and `read_artifact` refuse a paid model (`projectReads.artsHeld`), names included. When it tried, a line under the answer says why and what to do (`held` on the message). A node model reads them as before.

Left as it is: in Ask, a paid model still reads the earlier messages of the conversation, also answers that a node wrote from Artifacts, and an opinion used with **Answer again with this**. Holding those back would leave a paid model without most of the conversation in a project that has searchable files.
