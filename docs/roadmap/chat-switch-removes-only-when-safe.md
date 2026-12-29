---
title: Chat removes models only when the new one can be had
status: Built; untested on the real cluster
size: S
manual: Needs a node with a full disk and a model source that fails; unit tests cover it (cmd/outpost/chat_switch_removal_test.go)
---
Before chat (or a load by name) removes models from a node to make room, the new model is added to the library and, when the node downloads it itself, its source is asked for every file (`sourceStillHas` in `chat_switch.go`). Each removal is skipped when a person has loaded or unloaded on the node since the plan, or the model is loaded or pinned by then. A card's answer must carry the card's id (turning a load down may leave it out), so a late tap on an old card approves nothing. A removal that could not be sent no longer shows as "removing". Untested: the real cluster; a download that fails part way still leaves the removed models gone, because the room is needed first; a controller that cannot reach Hugging Face while its nodes can will now refuse such a swap.
