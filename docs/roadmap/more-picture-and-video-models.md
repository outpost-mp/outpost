---
title: Twenty more picture and video models
status: Built (this PR); untested on graphics cards and on a real cluster
size: M
manual: Make one picture or clip with each model on a node with enough memory; unit tests check the list, the arguments and the settings (`gen_tune_test.go`)
---
The list had four models. It now has 24, from Stable Diffusion 1.5 (1.9 GB) to LTX 2.5 (42 GB), each with the text encoders
and VAE it needs (`imageCatalog` in `imggen.go`). The table in `docs/images-generation.md` says which of them have made a
picture with a real `sd-server` and which have never been run.

- **Settings a model needs** (`GenTune`): flow shift, scheduler, a fixed list of sigmas, distilled guidance and VAE tiling go
  along with each picture. A fixed list belongs to the model's own number of steps, so it is left out for any other.
- **Build numbers.** `MinBuild` is the first stable-diffusion.cpp build that knows the model, read from its history. The
  controller replaces an older copy before the first picture, and the node's too. A build whose name has no number is taken
  as new enough.
- **Older nodes** do not know these settings and would draw badly without a word, so a model with `MinBuild` goes only to nodes
  that report `node.gen.tune`.
- **Video could not start.** The node passed `-M vid_gen`; that is an option of `sd-cli`, and a real `sd-server` (build 1352)
  prints its usage and exits. The argument is gone. Nodes have to be updated for it.
- **The page** starts from the size and frame rate of the model chosen, lists only models of the kind chosen, and marks those
  nobody has run as "Not tried yet" (`Untried`; remove it once a model has worked).

**Not in the list:** HunyuanVideo 1.0 (stable-diffusion.cpp runs only 1.5). Models that work from a picture came after:
`start-from-a-picture.md`.

**Tried on 2026-12-30** with `sd-server` build 1352 alone, on a processor and at small sizes (384 × 384 for most), each result looked
at: eleven of the new picture models, FLUX.2 klein 4B also from a picture, and Wan 2.1 (320 × 192, 20 steps, 13 frames; with 4
steps it gives only haze). **Wan 2.2 5B is still open:** a clip of 320 × 192 from a picture ran to the end and began with that
picture, but the frames after it fell apart. The size is far below what the model is made for, so try it at 832 × 480 on a
graphics card before changing its settings.
