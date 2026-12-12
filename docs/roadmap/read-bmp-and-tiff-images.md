---
title: Chats take BMP and TIFF pictures
status: Built (this PR); untested on the real cluster
size: S
release: 1.5
checks: live.read-bmp-tiff
---
Scans and old screenshots often come as TIFF or BMP, which the picker and the server refused. They are now turned into PNG when they arrive, like WebP since [webp-to-png](webp-to-png.md): `imageToPNG` in `tasks_images.go` uses `golang.org/x/image/bmp` and `golang.org/x/image/tiff`, from the same vendored module as WebP. `sniffImage` adds TIFF to Go's content sniffing. The pixel count is checked before decoding (at most 16 million) and the PNG must fit the 5 MB image limit. A multi-page TIFF gives its first page. Browsers other than Safari cannot draw a TIFF, so the picker cannot shrink a large one to JPEG as it does for photos (a TIFF over 5 MB is refused) and the chip shows no thumbnail. The image picker, the chat file picker and the drop filter (`IMG_TYPES` in `web/tools.js`) list the new types. Not covered: HEIC/HEIF (iPhone photos; there is no pure-Go decoder) and AVIF.
