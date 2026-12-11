---
title: Pinned models and models found on a disk
status: Built (this PR); untested on real nodes
size: M
release: 1.5
e2e: modelupload.py
---
`ModelRec.Pinned` (changed by `hand-pinned-only.md`: only a person's pin counts now; first built as set on every manual add, with records from before pinning loading as pinned): `reclaimableLocked` skips pinned models, so neither the disk-full clean-up nor a node's storage limit removes them from a node. `model_found.go`: the controller lists `.gguf` folders and loose files in its models folder that have no `model.json`, and nodes report the same in `Hello.StrayModels` (`node_strays.go`; folders with a `.part` file are skipped). `POST /api/models/adopt`: on the controller the files are recorded (Source `disk`) and checked in the background by the upload code; on a node `model.adopt` writes the manifest and `ModelInfo.Files` lets the controller record a Source `node` model (stored on that node only, other nodes copy it from there). `POST /api/models/{name}/pin` pins or unpins. The controller's copy freeing after a node holds a model (`freeControllerCopy`) is not changed by pinning.
