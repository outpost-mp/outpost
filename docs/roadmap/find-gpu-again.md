---
title: A node looks for its graphics card again by itself
status: Built (this PR); untested on real Windows, macOS and the real cluster
size: S
manual: A graphics card that is missed once cannot be staged in the lab; unit tests replay it (`node_gpulook_test.go`, `gpu_unused_test.go`)
---
Seen on a real cluster: after an update a Windows node with one AMD card started with an empty list of graphics cards.
Its next llama.cpp install fetched the build for machines without a card, and its model answered about 3.5 times slower
until the node was restarted by hand.

**Cause.** The Windows node read its graphics cards once per start and kept the answer, also an empty one, without a line
in the log. The controller then took the empty list at its word and replaced the Vulkan build. After a restart the card was
there again, but the model stayed on the processor's build until its next load. Why Windows gave no card that one time is
not known; the node now logs what Windows said.

**What it does now.**

- Windows: an empty list is read again at the next look; only a list with a card in it is kept (`hw_windows.go`).
- A node remembers the cards it had last (`graphics-cards.json` in its data folder). While it finds none it looks again:
  after 3 seconds, then at growing waits up to 5 minutes, for as long as it takes. A node that never had a card stops after
  about ten minutes (`node_gpulook.go`). It tells the controller at once when a card is found. This is for Linux too, where
  a driver can come up after the node.
- While a known card is missing, the controller keeps the node's Vulkan or CUDA build of llama.cpp and
  stable-diffusion.cpp. Those run on the processor as well.
- A model that runs on the processor although the node has a card (loaded before the card was found, or on the
  processor's build) is loaded again when nothing uses the node (`gpu_unused.go`). At most once an hour, with longer waits
  after each further try. Not for pools, attached servers, a paused node, a game on the card, or a load with 0 GPU layers,
  and not while an update is being rolled out and checked. When the load on the card fails, the model goes back to the
  processor until the next try. When no build for the card can be installed, the running model is left alone.
- The node's History says when a card went missing, when it was found, and when the model was loaded again for it.

**Found and left.**

- Only a node that finds no card at all looks again. One of several cards that comes late is not noticed until the next
  hello.
- A card that was really taken out stays "missing", so the node keeps the GPU build and looks every 5 minutes. Both are
  harmless. Another card in its place replaces the memory.
- A pooled model whose main node missed its card is not loaded again by itself.
