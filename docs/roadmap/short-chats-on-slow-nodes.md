---
title: Short chats on slow nodes
status: Built (PRs 828, 833, 839 and NNN) and timed on a Jetson; the fourth round is untested on the real cluster
size: M
manual: The lab has no check that times a first answer on a CPU-only node; compare a five-word chat on such a node before and after
---
A five-word chat on the lab's jetson01 took nearly 4 minutes (2026-12-23), almost all of it reading a 4,414-token prompt, and its answer was recorded at 173 tokens a second where the node writes about 4.4.

**The prompt.** In a plain chat with nothing optional switched on, about 80% of the prompt is the cluster tools, the skills and their rules. A node measured to read under 100 tokens a second with the loaded model (`ReadTPS` on the node record, from calls that read 256 new tokens or more) now holds those back in plain chats until something the person typed is about them, or the model asks with `more_tools` (`cmd/outpost/chat_slow.go`). The cluster tools and the skills are held back separately, and once offered they stay for the rest of the chat, because a prompt start that changes is read again from the beginning. The hint about switched-off features is left out on such a node, three skills are listed instead of eight, and the title call sends only the question and the answer. Faster nodes, nodes not measured yet and project chats get the prompt they had.

Measured with Qwen3.5 4B (Q4_K_M) on a 4-core cloud machine reading about 22 tokens a second: the prompt went from 3,067 to 628 tokens and the first answer from 232 s to 34 s (the long run read at 15 tokens a second, the short one at 22; at equal speed the reading is about a fifth). New chats after the first read only the question, with either prompt, because llama-server keeps the shared start (also checked with Qwen3.5 0.8B, with other calls in between). In ten hand-written requests the 4B model answered the five ordinary ones directly and called `more_tools` for four of the five about the cluster that the word check had missed; the fifth ("Free up some room on attic-box") is caught by the word check once attic-box is a node's name.

**The speed.** The speed was all written tokens, hidden thinking included, over the time since the first word of the answer, so a long think followed by one word came out far too fast. It is now llama-server's own count and time of what it wrote (or, for other servers, the time since the first token of any kind), and an answer of fewer than 8 tokens has no speed. The same figure feeds the benchmark, routing and the Spending page. Nodes measure it, so it takes a node update.

When the model asks with `more_tools`, the longer start is read once more, so that one answer takes about as long as every first answer did before.

**On the jetson01 (2026-12-23, Qwen3.5 4B Q4_K_M, each asked once).**

| Question | Time | Prompt tokens | Of those from the cache |
|---|---|---|---|
| What is two plus two? (reading speed not measured yet: full prompt) | 228 s | 4,406 | 0 |
| What is three plus four? | 62 s | 959 | 0 |
| Name three rivers in France. | 44 s | 959 | 943 |
| What are my machines doing right now? (`more_tools`, then the cluster tools) | 343 s | 5,223 | 4,027 |

It read 22 tokens a second. Its thinking was 9 to 15 s of the first three.

**Second round (PR 833), from those timings.** The chat stayed busy 10 to 29 s after each answer was written, because the "remember this?" question (`cmd/outpost/memory.go`) ran before the answer was saved. In a plain chat on a slow node the answer is now saved first and the question asked afterwards; the next message in the chat ends it. And the word check knows "my machines", "which computer" and the like, which saves the short prompt and the `more_tools` call in the last row; that first answer still has to read the full prompt once, about 3 minutes there.

**Third round: short texts for the cluster tools (PR 839).** A question about the cluster needs those tools, and their descriptions and rules were about 1,600 of the 2,250 tokens such a chat starts with since the second round. On a slow node they now come in a short version (`clusterShortDefs` in `cmd/outpost/chat_slow.go`): about 1,460 tokens in all, so some 35 seconds less reading on the jetson01, by calculation. Faster nodes keep the long texts, which were tuned on more models.

Tool choice was compared with Qwen3.5 4B (Q4_K_M, temperature 0, no thinking) on 90 questions: 34 and 26 written for this, and the lab's own 30 (`testing/prompts/tool_questions.jsonl`). The first tool was right 88 times with the short texts and 87 with the long ones. The first short version sent "would a 70B model be usable on node01?" to `cluster_status`; one sentence in the rules fixed most of that, and the wording was changed after seeing the first two sets, so only the lab's 30 (29 right with either) are untouched by it. With thinking on, those 30 gave 30 right with the short texts and 29 with the long ones, and four answers written from tool results were right.

Left out: offering only the tools of one subject (status, models or tasks). That would save another 350 to 630 tokens, 16 to 29 seconds there, but a chat that moves to another subject then reads the whole start again, about a minute, and a wrong guess costs an extra model call.

**Timed again on the jetson01 (2026-12-23, dev.391, each asked once).**

| Question | Time | Prompt tokens of the last call | Of those from the cache |
|---|---|---|---|
| What are my machines doing right now? | 224 s (343 s before) | 3,619 | 2,423 |
| Which models can I load? | 332 s | 3,445 | 3,439 |
| What is three plus four? | 86 s, 34 s of it waiting for the chat before | 959 | 0 |
| Is node02 busy? | 196 s, 24 s of it waiting; the answer was empty | 3,617 | 2,421 |

**Fourth round, from those timings (PR NNN).** The cluster prompt was about 2,425 tokens there, not 1,460: that cluster has saved web APIs, whose tool and rules are about 600 tokens by their length. Those and the SSH tool are now a group of their own on a slow node, offered when the message names one or is about a server, a VM or an API. "Is node02 busy?" had its answer saved as thinking, because the model ended its turn without leaving its thinking; on every node such an answer is now asked for again without thinking. `cluster_status` called only the nodes with a ready model online, so an online node with nothing loaded was missing from both timings; it now lists every connected node, and names the offline ones. A title request that times out behind the next message is made again after the next answer. The models question thought for its whole budget (512 tokens, almost 2 minutes at 4.6 tokens a second) before it was asked to answer directly; that limit is unchanged.

**Decided against (2026-12-23): reading the built-in prompt ahead of time after a model loads.** It would save the first chat about half a minute, but only when a load happens with nobody waiting for it (an update, a restart, a load by hand) and a chat follows before the idle unload, one hour by default. The usual case is a model that unloaded for idleness and is loaded back when the person starts typing: the load alone (14 seconds on jetson01) takes about as long as typing a short message, so little time is left to read ahead in. Against that stands a new controller-to-node message, a background read that every request, unload, sleep and update has to be able to stop (llama-server only stops between batches, so it would have to be fed in small pieces), and a prompt that has to match the person's next chat exactly, or it is read for nothing. This was worked out from the code and the timings above, not tried. Worth another look if slow nodes are set to never unload.
