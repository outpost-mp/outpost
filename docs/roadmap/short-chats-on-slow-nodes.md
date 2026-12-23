---
title: Short chats on slow nodes
status: Built (this PR); tried with a real model on a cloud machine, untested on the real cluster
size: M
manual: The lab has no check that times a first answer on a CPU-only node; compare a five-word chat on such a node before and after
---
A five-word chat on the lab's jetson01 took nearly 4 minutes (2026-12-23), almost all of it reading a 4,414-token prompt, and its answer was recorded at 173 tokens a second where the node writes about 4.4.

**The prompt.** In a plain chat with nothing optional switched on, about 80% of the prompt is the cluster tools, the skills and their rules. A node measured to read under 100 tokens a second with the loaded model (`ReadTPS` on the node record, from calls that read 256 new tokens or more) now holds those back in plain chats until something the person typed is about them, or the model asks with `more_tools` (`cmd/outpost/chat_slow.go`). The cluster tools and the skills are held back separately, and once offered they stay for the rest of the chat, because a prompt start that changes is read again from the beginning. The hint about switched-off features is left out on such a node, three skills are listed instead of eight, and the title call sends only the question and the answer. Faster nodes, nodes not measured yet and project chats get the prompt they had.

Measured with Qwen3.5 4B (Q4_K_M) on a 4-core cloud machine reading about 22 tokens a second: the prompt went from 3,067 to 628 tokens and the first answer from 232 s to 34 s (the long run read at 15 tokens a second, the short one at 22; at equal speed the reading is about a fifth). New chats after the first read only the question, with either prompt, because llama-server keeps the shared start (also checked with Qwen3.5 0.8B, with other calls in between). In ten hand-written requests the 4B model answered the five ordinary ones directly and called `more_tools` for four of the five about the cluster that the word check had missed; the fifth ("Free up some room on attic-box") is caught by the word check once attic-box is a node's name.

**The speed.** The speed was all written tokens, hidden thinking included, over the time since the first word of the answer, so a long think followed by one word came out far too fast. It is now llama-server's own count and time of what it wrote (or, for other servers, the time since the first token of any kind), and an answer of fewer than 8 tokens has no speed. The same figure feeds the benchmark, routing and the Spending page. Nodes measure it, so it takes a node update.

When the model asks with `more_tools`, the longer start is read once more, so that one answer takes about as long as every first answer did before.

Not built: reading the built-in prompt ahead of time after a model loads, which would remove the remaining wait for the first chat.
