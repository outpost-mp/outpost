---
title: Pause and resume model downloads
status: Built (this PR); untested on real nodes and big files
size: S
release: 1.5
e2e: modelupload.py
---
Controller downloads: `POST /api/models/{name}/pause` and `/resume`; status `paused` keeps the `.part` files; a restart turns a running download into `paused`. Each start bumps `ModelRec.gen` and waits for the previous run to exit (`startModelWorkLocked`), so a stale run cannot overwrite the record or the file. Node downloads: `model.fetch.stop` (`ModelFetchStop`, `node_fetch_stop.go`) cancels `fetchModel`, which reports `paused`; the controller ends the load setup first (`handlePauseNodeDownload`). Resume on a node is a normal load. Older nodes ignore the stop.
