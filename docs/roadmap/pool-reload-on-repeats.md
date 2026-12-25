---
title: A pooled model whose answers collapse into repeats is loaded again
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a pool that goes wrong while it runs; node_poolcollapse_test.go covers it with a stand-in llama-server.
---
Idea 5 of the 2026-12-24 look at similar projects: pooled models elsewhere began to answer every question with one word or sign repeated, until somebody loaded them again. The controller ends such an answer in chats and tasks, but the next question met the same pool, and answers for outside apps had no check.

- **What counts** (`cmd/outpost/node_poolcollapse.go`): an answer or its thinking that ends in 2,000 bytes of one piece of up to 16 bytes, or 10,000 inside a code block. Blanks do not count, and longer pieces are the model's doing. The node looks at every answer of a pooled model, whoever asked, also one that was stopped.
- **Before the next question** the node asks its own short question (that of the pool test) while others wait (up to 90 seconds, then they are refused as during that test). At every second such answer in a row it asks the one with a long text too. When its own question only gets repeats, llama-server is started again and connects to its helpers anew. The node's History says why.
- At most once in 30 minutes, counted from when the model is back. A weak model that repeats itself while the pool answers the node's question is left alone, and so is one that still repeats itself right after it was loaded again, until the next load.
- Answers that run on other slots at that moment are cut off when the server is started again.

**Found and left:** the node starts only its own server again, not the helpers' programs (the pool keeper may form the whole pool anew when it sees the gap).

Untested: a real pool that loses its way, Windows, macOS.
