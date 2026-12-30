---
title: Slow nodes give way to much faster ones in Auto chats
status: Built (this PR); untested on the real cluster
size: S
manual: Needs two real nodes of very different speed; send a coding message in a project chat on Auto and see in Details which node answered
---
A project chat on Auto had every answer from a CPU-only node at about 7 tokens a second, the first after nearly six minutes, while another node answered at 51. A coding message preferred any node with a catalog coding model over a general one however slow, and the node that answered a chat last got its follow-ups.

A node writing under 20 tokens a second now gives way to a free node at least three times as fast (`cmd/outpost/chat_faster.go`), in the first pick and in follow-ups. The faster node's model must be of the same size class or bigger and able to do the work, and a model a person chose for Coding or Vision is kept. Reading the chat again on the other node is weighed against the time saved over two answers of 600 tokens. No setting. API calls and tasks are picked as before.

Untested: the real cluster, real speeds and prompt reading times.
