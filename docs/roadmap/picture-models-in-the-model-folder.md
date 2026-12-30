---
title: Picture and video models are kept in the model folder and copied from the controller
status: Built (this PR); untested on a real network folder and a real cluster
size: M
manual: With a network folder marked "Download here", ask for a picture with a model that no node has; the folder gets `img-<id>/` and the node copies from the controller. Unit tests replay it (`picture_models_test.go`)
---
Each node used to fetch a picture model (2 to 42 GB) from Hugging Face for itself, and the folder that holds the other models
never got a copy.

- **A library record** (`picture_models.go`): `ModelRec` with `Source: "picture"`, named like the folder on a node
  (`img-<id>`), with a repository for each file (`HFRepos`), because the encoders and the VAE often come from other places.
  Download, resume, checksums, network folder, copies between nodes and removal are the code that chat models use.
- **When:** by itself if a folder is marked *Download here*; else on request (`POST /api/images/models/{id}/store`, a button on
  the model's card).
- **A picture never depends on it:** with the folder away, or the download paused or failed, the node goes to Hugging Face as
  before.
- **Never a chat model:** `kind()` is `picture`, so choices, loads, the API's model list and the chat tools leave it out. It is
  never freed from the controller to save space, since the record has no single repository to go back to.
- **The folder scan** counts files of any type in an `img-<id>` folder; elsewhere it still looks only at GGUF files. Without
  this the encoders in safetensors files would have looked deleted two minutes after the download.

**Going back to an older Outpost:** nothing is deleted, but that version lists these records as chat models, and marks those in
a network folder as failed. After updating again, press **Retry** on them.

**Choices:** each model keeps its own copy of a shared encoder (simple to remove, some disk space lost); a model that a node
already has is not copied back into the folder.
