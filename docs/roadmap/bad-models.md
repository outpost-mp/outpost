---
title: Badly behaved models and engines
status: Built (this PR); tested with a stand-in model server on a cloud machine, untested on the real cluster
size: M
e2e: badmodels.py
---
A stand-in model server gave answers in 52 broken ways to chats, project chats, tasks, the four API styles and `outpost ask`. What broke first, and what changed:

| The model or its server | Before | Now |
| --- | --- | --- |
| Never stops writing, whatever the length limit | Ran until the 15 minute limit, or filled the chat with megabytes on one line | Cut off at the limit (a little slack; 8 MB at most) |
| Repeats itself | Chats: ran to the length limit, and the thinking too | Stopped after 5,000 repeated characters with a note, as in tasks |
| Stops halfway but keeps the connection open | Held the node for 15 minutes | Ended after 5 minutes without a word (10 when the server cannot say what it is doing, and not at all when it may be writing a tool call unseen) |
| Freezes, and the person presses Stop | Nobody checked the server, so the next person hung too | Checked at once and restarted |
| Health check answers, model thread stuck | Never noticed: only the health check was asked, and newer servers send "still here" lines that counted as output | `/slots` is asked too; restarted when one question stays open for 10 minutes |
| Crashes or fails at once | The node was always the free one, so it took and failed all API calls until its next report (22 of 40 in the test) | It gets nothing new for 5 s |
| Fails or is stopped halfway | The text written so far was thrown away | Kept in the chat, copied with Copy, and part of the next turn |
| Only thinks, or only asks for tools | A blank answer, saved as a good one | A message that says which it was |
| `<think>` in the answer | Shown as the answer, and became the chat's title | Goes to the thinking (in a stream a lone `</think>` still shows, the text before it has gone out already) |
| Broken tool calls: no name, no id, arguments that are not JSON | Dropped as "empty answer", or sent back as they were, which makes llama-server refuse the rest of the conversation | Repaired where the meaning is clear; the rest are answered with an error the model can read |
| Whole answer as one JSON document, `data:` without a space, one torn line, an error as plain text | "Stopped in the middle of the answer", and two nodes left alone for 15 s | Read as meant |
| Error pages | HTML and raw JSON in the chat | One line that says what came back |
| Impossible numbers (-7 tokens, 10^15 tokens) | Counted in the statistics and passed on | Clamped or left out |
| Colour codes and control characters | In titles, and printed raw to the terminal by `outpost ask` | Removed |
| `outpost ask` with an empty answer | Printed nothing, exit code 0 | Says so, exit code 1 |

Held without a change: no crash of Outpost itself, no answer in the wrong chat, broken UTF-8 (shown as �), lines of 20 MB, 500 tool calls at once (128 are kept).

Left alone on purpose: template tokens that leak into an answer (`<|im_end|>`), because cutting them would damage answers about them; API calls are not repeated on another node after a failure, the client gets the error and decides.

Code: `node_reply.go` (reading and repairing replies), `node_watchdog.go`, `chat_partial.go`, `restBroken` in `controller_jobs.go`. Tests: `testing/e2e/badmodels.py` (nightly), `node_reply_test.go`, `chat_partial_test.go`, `watchdog_test.go`. The answers of `/slots` and the refusal of broken arguments were checked on a real llama-server; vLLM's and other engines' faults only on the stand-in.
