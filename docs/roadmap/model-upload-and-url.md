---
title: Upload a model and add one from a web address
status: Built (this PR); untested on a real network, big files or behind a reverse proxy
size: M
release: 1.5
e2e: modelupload.py
---
`model_upload.go`: `POST /api/models/upload` (names, sizes, split and mmproj checks, disk room) then `PUT /api/models/{name}/upload/{index}?offset=N` in 32 MB chunks (64 MB cap); the controller keeps `<file>.part`, answers 409 with what it has on a wrong offset, checks the `GGUF` magic, records the SHA-256 and flips the model to ready when all files are whole. `model_url.go`: `POST /api/models/url-check` probes a link (GET Range 0-3: size, name, magic; split parts found from part 1); `POST /api/models` with `url` downloads to the controller through `webClient` (dialer refuses local addresses unless `allow_local`, covers redirects, local-only mode applies), no token sent, optional SHA-256. Both set `ModelRec.Source` ("upload" or "url"): no Retry for uploads, no Free controller space or Release (the controller's copy is the only one).
