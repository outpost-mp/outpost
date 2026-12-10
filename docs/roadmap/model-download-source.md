---
title: Download models from a mirror
status: Built (this PR); untested against a real mirror or on real nodes
size: S
release: 1.5
manual: needs a real mirror and a node; the stub only checks URLs, the token rule and the node's base check
---
Settings → Models → Advanced, "Download models from" (`Settings.ModelSource`, `model_source.go`). Empty means huggingface.co. Used for the file listing, checksums, header reads, controller downloads and the URLs sent to nodes (`ModelFetch.Base`; a node refuses URLs outside it). The Hugging Face token goes only to huggingface.co. The catalog already keeps its last good copy (`catalog_remote.go`), so nothing extra for "keep the last good model list". ModelScope is not supported (different API).
