---
title: A connector call written as text in an answer with outside text always asks
status: Built (this PR)
size: S
manual: Unit test TestConnectorTextCallInMarkedAnswerAsks. By hand with a real local model that writes calls as text: read a web page, then watch a connector tool set to Always still show its card.
---
Threat model `reviews/agent-tools-threat-model.md` (AT-9). A call the model wrote as text (read by `textToolCalls`, ids `text1`…) may be an echo of a line it read. When the answer already holds outside text, the connector card now shows for such a call whatever the tool's policy or Always allow says. Native calls keep the existing rules. Code: `cluster_tools.go` (`run`), `connectors.go` (`run`, `fromText`).
