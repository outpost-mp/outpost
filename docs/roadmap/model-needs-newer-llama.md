---
title: Know which llama.cpp a model needs; load without pictures when only they fail
status: Built (this PR); untested on the real cluster
size: M
manual: Needs a node whose llama.cpp is older than a model's picture part, with a real model; unit tests use a stand-in llama-server.
---
The first load of Muse Glimmer 1.5 30B on a node with llama.cpp v1.2.0 (b13368) failed: the model's picture part uses
the `muse-glimmer-1.5` projector, which llama.cpp has from b13489. `model_needs.go` lists the first llama.cpp build for
each architecture and, on catalog entries, for picture parts (`min_build`, `pictures_build`), all read from
llama.cpp's history. A node that cannot get such a build (compatible builds, a build pinned in Settings) is not offered
or picked for the model, or is told its pictures will not work; other nodes get the newest build at load even when the
settled one is older. `node_pictures.go` loads a model without its projector when llama-server says only that failed,
after checking the files for damage, and the heartbeat says so (`no_pictures`).

Found and left: pools run the pool's build and are not asked whether it is new enough; a model added from a web address
or a file is judged by its architecture only, not by its picture part (the load fallback covers it); the Load model
dialog's list shows no note until the load is refused. Untested: real nodes, Intel Macs, a real Muse Glimmer load.
