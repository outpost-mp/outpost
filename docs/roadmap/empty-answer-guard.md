---
title: No blank answers from very small models
status: Built (this PR); the retry path is unit-tested, the real 0.5B model only by the next lab run
size: S
release: 1.5
checks: live.background-notes
---
The December lab rerun (Gitea run 264) found that node01's 0.5B model sometimes saved an empty chat answer: with local web search on, a small model gets "search once, then answer", and with the results after the question the model wrote 7 tokens and no text (4 of 4 hand tries; the same question alone gets an answer). Two changes in `cmd/outpost/chat_tools.go` and `chat.go`:

- In "search once, then answer", an empty reply (no text, thinking or tool call) is asked again once without the search results, with a note saying so.
- A chat answer with no text, thinking, runs or tool chips is saved with the error "the model gave an empty answer; try again, or use another model", so it shows Retry instead of a blank bubble that looks like a hang.
- An answer that is nothing but a `[[offer: ...]]` marker, with no card to show for it, gets the same treatment: the marker was removed after the check above, which left a blank message with no error (`takeChatOffer`). Found by reading the code after a lab failure drill saved a blank answer (2026-12-22). It fits what that drill showed but is not proven to be its cause: the raw model output was not kept.

- Models of 3B or smaller are no longer told which features are switched off (2026-12-23). The first lab2 soak slices failed on empty answers, 3 to 5 in 100: the hint ends with an example marker, and the model answered with only that marker. Tried by hand on the same 0.5B model (Qwen2.5-Coder, Q4_K_M, 150 short questions each way): marker only 20 times and marker plus text 23 times with the hint, 0 and 0 without it. Bigger models still get the hint, and a small model that says in plain words that it cannot search still brings up the card. Project chats keep their own web search hint.

`live.background-notes` asks each loaded model a short request and fails on an empty answer, so the lab run covers it.
