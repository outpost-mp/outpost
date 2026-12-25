---
title: Second opinions in chats, from an advisor model
status: Built; tested with stub models, untested on the real cluster
size: M
release: 1.0
e2e: opinion.py
---
Approved by the owner on 2026-12-25 ("useful in chats in a different way"). A chat on a small model gets a click-away check by a bigger one.

- **One setting** (`Settings.Advisor`, Settings → Models → Advisor): off, a model of this cluster by name (whichever node has it loaded), a Claude model, or the saved OpenRouter model. Meant to be shared with anything else that asks for advice.
- **The call** (`advise`, `advisor_model.go`): waits in the fair line for a node, 6 minutes at most, the monthly cap and the account's right to use paid models are checked first, cost goes to the Usage page under the chat. The caller never holds a node while it asks, so an advisor on the same node cannot make both wait for ever.
- **In a chat** (`chat_opinion.go`, `POST /api/chats/{id}/opinion`): the opinion is saved on the answer. The chat is not busy meanwhile. Regenerate with `"opinion": true` answers again with it. An opinion on an answer that read text from outside passes that mark on, so the next answer also asks before it changes anything.
- **Artifacts:** a paid advisor is refused when the chat used them (artifacts-stay-off-paid-models.md).
- **Settings that save themselves** no longer ask "Leave without saving?" when you leave right after changing a dropdown (Best of N had this too).

Not built: asking the advisor without a click when the chat's model gets stuck. Untested: real Claude and OpenRouter as advisor, the real cluster, Safari and Firefox.
