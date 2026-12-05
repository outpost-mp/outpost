---
title: After outside text, read_page opens only given addresses; connectors switch Always allow off for cluster actions
status: Built (this PR)
size: S
manual: Unit tests TestReadPageLimitedAfterOutsideText and TestAlwaysAllowIgnoredWithConnectors. By hand with a real local model: search, then ask it to open a page that only a result page linked to; it should ask you to paste the address.
---
Threat model `reviews/agent-tools-threat-model.md` (AT-11, AT-12). Once an answer holds outside text (a search, a page, a document from a link, a connector reply, a held task's output), the `read_page` tool opens only an address the person wrote in the conversation or one that this answer's own search returned; anything else gets a message asking the person to paste the address. This stops private text leaving in an address or query string. In a chat with a connector switched on, the cluster actions (start a task, load, unload) ask even if **Always allow** was chosen, because connector tool descriptions come from outside servers. Code: `chat_tools.go` (`webStats.userURLs/foundURLs`, `pageBlocked`), `cluster_tools.go` (`confirm`), `chat_project.go`, `projects_chat.go`. Known limit: addresses inside documents added to the message count as the person's own.
