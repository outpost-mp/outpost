---
title: A node notices that its graphics card cannot be used
status: Built (this PR); untested on the real cluster, real NVIDIA drivers, Windows and macOS
size: S
manual: A driver updated under a running machine cannot be staged in the lab; unit tests replay it (`hw_trouble_test.go`)
---
Seen on a real cluster: a package manager updated the NVIDIA driver while the old kernel module was loaded. The node
went on with Vulkan's software renderer, showed the card with 65 GB of video memory (the machine's RAM) instead of 8,
kept getting work and took up to 29 minutes for an answer, with no warning anywhere.

**What it does now.**

- The memory of an NVIDIA card is read from Vulkan only for an NVIDIA device, never from a software renderer
  (`parseVulkanHeap`).
- On Linux a node reads what `nvidia-smi` says when it fails (driver updated, not running, card not found or lost), and,
  when `nvidia-smi` gives nothing, asks `vulkaninfo` whether an NVIDIA device is there at all. Such a card is left out of
  the node's cards and the node says why, on the Nodes page and in its History (`hw_trouble.go`). The speeds it reads
  every few seconds notice it while the node runs.
- From there it is like a card that was not found ([find-gpu-again](find-gpu-again.md)): the node keeps looking, its
  llama.cpp build stays, and the model is loaded on the card again once it works. With no usable card at all, a model is
  loaded with 0 GPU layers.
- While its model runs without the card, a node gets task work only when no other node with a model that is not tiny is
  ready, and another copy of the same model is asked first. Its measured speed is not counted.

**Found and left.**

- AMD and Intel cards are not asked anything new: without their kernel driver they are not listed at all, which the
  look for a missing card already covers.
- Only a card that is missing altogether, or an NVIDIA one that says what is wrong, is noticed. A card that just gets
  slower (heat, another program) is not, and nothing compares a node's speed with what it was before.
- Picture and speech servers on a node with an unusable card are not handled in a new way.
- A model that was already running when the driver was updated keeps using the card until it is loaded again.

Also fixed with it: after a compute error the node asks a tiny test question, and reported "lost its graphics card" when
that question merely was turned away or timed out. It now says so only when the test fails with a compute error too, or
the server ends at it (`node_watchdog.go`).
