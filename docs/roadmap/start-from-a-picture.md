---
title: Pictures and clips that start from a picture
status: Built (this PR); untested on graphics cards and on a real cluster
size: M
manual: On the New image page choose FLUX.1 Kontext dev, add a photo and ask for a change; then Wan 2.2 image-to-video with the same photo. Unit tests cover the request, the storage and the job (`gen_input_test.go`)
---
Three new models work from a picture: FLUX.1 Kontext dev and Qwen Image Edit 2509 change one, Wan 2.2 image-to-video A14B makes a
clip that starts with it. Seven models of the list can use one too (`ImageModelDef.Input`): FLUX.2 klein 4B, klein 9B and dev,
FLUX.3 klein, Qwen Image 2.1 and its Turbo, and Wan 2.2 5B, as stable-diffusion.cpp's own recipes say.

- **The picture** is checked and turned into PNG or JPEG like a chat picture, stored as `input.png` or `input.jpg` in the
  request's folder, served only to the owner (`GET /api/images/{id}/input`) and deleted with the request (`gen_input.go`).
- **To the node** it goes inside the job (`GenSpec.Input`) and on to `sd-server` as `ref_images` or `init_image`. It is never
  written there.
- **Older nodes** would ignore the picture and draw something else, so a request with one goes only to nodes that report
  `node.gen.input`. Requests without one still go to older nodes.
- **The page:** an **Add a picture** button while such a model is chosen, paste into the prompt, and a size with the shape of the
  picture. Models that need one are never chosen by themselves, nor offered by the chat.

**Not built:** more than one picture, a mask for part of it, a last frame, and `/v1/images/edits`.
