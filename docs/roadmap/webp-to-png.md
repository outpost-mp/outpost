---
title: WebP pictures work with local vision models
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.read-webp
---
llama-server cannot read WebP and answered "Failed to load image or audio file" (live lab run, 2026-12-12). The controller now turns an uploaded WebP picture into PNG when it arrives (`decodeImages` in `tasks_images.go`, decoder `golang.org/x/image/webp`, vendored), and WebP pictures saved before this are turned into PNG when they are sent (`imageURI`, `roundImages`). Dimensions are checked before decoding (16 megapixels at most) and the PNG must fit the 5 MB per-image limit, otherwise the upload is refused with a message. Animated WebP is refused by the decoder. The OpenAI-compatible API passes a client's data URIs through unchanged.
