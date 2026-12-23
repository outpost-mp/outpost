---
title: Small review findings in chat, knowledge and tools
status: Built (this PR)
size: S
manual: Covered by Go tests only (review_lows_chat_test.go)
---
The Low findings of the December 2026 line-by-line review for chat, stored documents, saved tasks and tools that were still real (CH-7 to CH-9, KN-6 to KN-12, TS-4 to TS-11, TS-13, TS-14).

- **Chat:** while a typed command such as `/ssh` or `/start` runs, the chat counts as busy, so a message sent meanwhile waits its turn and Stop reaches the command. Stopping an answer that was moving to another node no longer leaves a note that it was answered there. Whose turn an answer is, is decided when the message is sent; a later click by someone else does not change it.
- **Outside text:** an uploaded skill that a person picks marks the answer as having read outside text for small models and agent chats too.
- **Call captures:** the summary and memory calls of an answer are not kept, as documented, and a long request always leaves room for the reply.
- **Documents:** long passages in Chinese, Japanese and similar scripts are shortened to what the search model can read (the whole file used to fail). An archive with thousands of documents names a few it did not read and counts the rest. A document and a text file with matching names no longer overwrite each other. Cuts never land in the middle of a character.
- **Saved tasks:** a paused schedule is not reported as missed after a restart. An edit at the minute a run is due does not start it twice. The limit of 100 is per person.
- **Clearer errors:** a node that is slow to answer is no longer reported as running an older Outpost, and research that reaches its time limit says so.
- **Web lookups:** IPv6 addresses that carry an internal IPv4 address are refused like that address.
- **Routing model:** questions about projects in non-Latin scripts are shortened to fit.
