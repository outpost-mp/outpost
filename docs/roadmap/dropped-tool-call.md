---
title: A tool call that llama-server loses is asked for again
status: Built (this PR); not tried on a real node
size: S
manual: Depends on a model writing a call that llama-server cannot read; unit tests replay the error
---
llama.cpp issue 36078: llama-server streams the start of a tool call, cannot read the finished one, and ends the answer with "Invalid diff: now finding less tool calls!". A chat or task failed on that at once.

It now counts as a call that could not be read (`toolCallParseError`): the model is told, and asked again. If it is the very first call of an answer, a chat asks once more with its tools and then answers without them; later in an answer, and in agent work, the usual two extra tries apply. No tool of the failed answer has run, because calls run only when the whole answer is there. The error text no longer repeats what the model wrote (`streamError`, `node_reply.go`). Programs that call `/v1` get the error as before: the start of the call may have reached them, and their libraries try again by themselves.
