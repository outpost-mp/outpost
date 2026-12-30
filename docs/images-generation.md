# Image generation

Nodes can make pictures with [stable-diffusion.cpp](https://github.com/leejet/stable-diffusion.cpp)
(MIT license), installed and run by Outpost the way it handles llama.cpp: the controller keeps a copy of the
release, a node downloads it, and the node starts `sd-server` for a picture and stops it after 3 idle
minutes. The node keeps the runtime and the model files and deletes every picture as soon as the controller
has it; results live on the controller under `generations/` and are removed after **30 days** or when they
pass **5 GB** (oldest first; both limits can be changed, 0 means no limit; a result marked *keep* stays).

The built-in models are [listed below](#the-models). A node gets the model files from the [library's copy](#where-the-model-files-are-kept) if there is one, else from Hugging Face. The memory estimate
knows that a picture model is several files and that its text encoders can wait in system RAM
(`--offload-to-cpu`) while the picture is drawn; the real compute buffer a node reports after a run replaces
the guess for that node and size. Asking for a picture unloads that node's chat model (it loads again on the
next request). Several pictures in one request are spread over every fit node.

API (same sign-in or API token as the rest): `GET /api/images/models`, `POST /api/images`
(`{"model","prompt","count","width","height","steps","cfg","seed"}`), `GET /api/images`,
`GET /api/images/{id}`, `GET /api/images/{id}/files/{n}`, `POST /api/images/{id}/cancel|retry|keep`,
`DELETE /api/images/{id}`, `GET|POST /api/images/settings`. For an admin: `POST /api/images/models/{id}/install`
(`{"node"}`), `POST /api/images/models/{id}/store` and `POST /api/images/models/{id}/accept`. Nodes need this version (`node.gen`).
**Untested on real hardware:** Vulkan on AMD cards, memory numbers, speeds, Windows and macOS. Everything was
tested against a stand-in `sd-server`.

## The models

Sizes are the whole download, with the text encoders and the VAE each model needs. **Accept** means that the license limits
what you may do with the results, so an admin accepts it once before the first use. **Tried** says what Outpost's
developers have seen: *real program* is one small picture or clip made with these files and settings by a real
`sd-server` (build 1352) on a processor, not on a graphics card; *no* means that the files and settings were only read from
the model's own page and stable-diffusion.cpp's, and the page marks the model **Not tried yet**. *Not noted* is a model from before this list was kept.

| Model | Id | Makes | Download | Size | License | Tried |
|---|---|---|---|---|---|---|
| FLUX.1 schnell (Q8) | `flux1-schnell-q8` | Picture | 22.5 GB | 1024 × 1024 | Apache-2.0 | not noted |
| SDXL-Turbo | `sdxl-turbo` | Picture | 6.7 GB | 512 × 512 | Stability AI non-commercial research license (**accept**) | not noted |
| Z-Image Turbo (Q4) | `z-image-turbo-q4` | Picture | 6.6 GB | 1024 × 1024 | Apache-2.0 | not noted |
| Wan 2.1 text-to-video 1.3B | `wan21-t2v-1.3b` | Video | 9.1 GB | 832 × 480 | Apache-2.0 | real program |
| Stable Diffusion 1.5 (Q8) | `sd15-q8` | Picture | 1.8 GB | 512 × 512 | CreativeML OpenRAIL-M | real program |
| Stable Diffusion XL base (Q8) | `sdxl-base-q8` | Picture | 4.7 GB | 1024 × 1024 | CreativeML OpenRAIL++-M | real program |
| Stable Diffusion 3.5 Medium (Q8) | `sd35-medium-q8` | Picture | 9.3 GB | 1024 × 1024 | Stability AI Community license (**accept**) | no |
| Stable Diffusion 3.5 Large Turbo (Q4) | `sd35-large-turbo-q4` | Picture | 11.1 GB | 1024 × 1024 | Stability AI Community license (**accept**) | no |
| FLUX.2 klein 4B (Q8) | `flux2-klein-4b-q8` | Picture | 6.6 GB | 1024 × 1024 | Apache-2.0 | real program |
| FLUX.2 klein 9B (Q4) | `flux2-klein-9b-q4` | Picture | 10.2 GB | 1024 × 1024 | FLUX non-commercial license (**accept**) | real program |
| FLUX.2 dev (Q4) | `flux2-dev-q4` | Picture | 32.4 GB | 1024 × 1024 | FLUX non-commercial license (**accept**) | no |
| FLUX.3 Image klein (Q8) | `flux3-klein-q8` | Picture | 8.4 GB | 1024 × 1024 | FLUX Kommunity License (**accept**) | real program |
| Qwen Image 2.1 Turbo (Q4) | `qwen-image-21-turbo-q4` | Picture | 9.2 GB | 1024 × 1024 | Qwen Research license (**accept**) | real program |
| Qwen Image 2.1 (Q4) | `qwen-image-21-q4` | Picture | 9.2 GB | 1024 × 1024 | Qwen Research license (**accept**) | real program |
| Ideogram 4.6 dev (Q4) | `ideogram-46-dev-q4` | Picture | 10.4 GB | 1024 × 1024 | Ideogram 4.6 non-commercial license (**accept**) | real program |
| ERNIE Image Turbo (Q4) | `ernie-image-turbo-q4` | Picture | 7.0 GB | 1024 × 1024 | Apache-2.0 | real program |
| MOSS Image SFT (Q4) | `moss-image-sft-q4` | Picture | 8.7 GB | 1024 × 1024 | Apache-2.0 | real program |
| Ovis Image 7B (Q4) | `ovis-image-7b-q4` | Picture | 9.0 GB | 1024 × 1024 | Apache-2.0 | real program |
| FLUX.1 Kontext dev (Q4) | `flux1-kontext-q4` | Picture | 11.6 GB | 1024 × 1024 | FLUX non-commercial license (**accept**) | no |
| Qwen Image Edit 2509 (Q4) | `qwen-image-edit-2509-q4` | Picture | 17.6 GB | 1024 × 1024 | Apache-2.0 | no |
| MiniMax H3 Image (Q4) | `minimax-h3-image-q4` | Picture | 29.9 GB | 2048 × 2048 | MiniMax H3 Image community license (**accept**) | no |
| Wan 2.2 5B (Q8) | `wan22-ti2v-5b-q8` | Video | 12.0 GB | 832 × 480 | Apache-2.0 | no |
| Wan 2.2 text-to-video A14B (Q4) | `wan22-t2v-a14b-q4` | Video | 23.8 GB | 832 × 480 | Apache-2.0 | no |
| Wan 2.2 image-to-video A14B (Q4) | `wan22-i2v-a14b-q4` | Video | 23.8 GB | 832 × 480 | Apache-2.0 | no |
| HunyuanVideo 1.5 (Q4) | `hunyuan-video-15-q4` | Video | 11.9 GB | 832 × 480 | Tencent Hunyuan Community license (**accept**) | no |
| MiniMax H3 (Q4) | `minimax-h3-q4` | Video | 33.0 GB | 864 × 480 | MiniMax H3 community license (**accept**) | no |
| LTX 2.5 distilled (Q4) | `ltx-25-distilled-q4` | Video | 38.8 GB | 768 × 512 | LTX 2.x community license (**accept**) | no |

Each starts from its own size, steps and other settings. A size far from the one a model was made for gives poor
pictures.

**Newer models need a newer stable-diffusion.cpp.** Every model above but the first four names the first build that can
run it. When the copy on the controller is older, the controller fetches the newest build before the first picture and sends
it to the node. These models also need this version of Outpost, or a newer one, on the node: an older node is left out,
with "update this node's Outpost to use this model".

## Starting from a picture

Some models work from a picture of yours. Their card says **Needs a picture** or **Can use a picture**, and with one of them
chosen the New image page shows **Add a picture** (you can also paste one into the prompt).

- **Change a picture:** FLUX.1 Kontext dev and Qwen Image Edit 2509 need one. Say what should be different: "make it night",
  "remove the car". The FLUX.2, FLUX.3 and Qwen Image 2.1 models can take one as an example to draw after.
- **Bring a picture to life:** Wan 2.2 image-to-video needs one as the first frame of the clip; Wan 2.2 5B can use one.

The size follows the shape of your picture; you can choose another. The picture may be PNG, JPEG, WebP, BMP or TIFF, up to
5 MB and 16 million pixels (the page makes larger photos smaller). It is stored on the controller beside the results, only its owner sees it, and it is
deleted with them. A node gets it with the job and never writes it to its disk. **Variations** and **Use prompt** bring it along.

In the API it is `image` in `POST /api/images` (base64 or a `data:` address); without `width` and `height` the size follows it.
`GET /api/images/{id}/input` gives it back. Only nodes with this version (`node.gen.input`) are given a picture; without one, older
nodes go on working with the models that can do both.

## Where the model files are kept

Picture and video models are large, and every node that makes pictures needs its own copy. Outpost can keep one in the model
library, so that it crosses the internet once:

- **With a network folder marked *Download here*** (Settings → Models → *Model folders on the network*), this happens by
  itself. The first node that needs a picture model has it downloaded to `<folder>/img-<model id>/`. That node and every
  later one copy it over your network, from the controller or from another node.
- **Without one**, nodes download from Hugging Face themselves. **Keep a copy on the controller**, on the model's card on the
  New image page, stores it on the controller's own disk instead.

The card shows the copy and its progress, and the model is listed on the Models page with the tag **Pictures**, where you can
pause, resume or remove it. If the network folder is away, the download to it is paused or has failed, or the copy cannot be read, a node fetches the
model from Hugging Face itself, so a picture still gets made. A model that a node already has is not copied into the folder by
itself: press the button for that. Models that share a text encoder each keep their own copy of it. A node that runs out of disk space may remove a picture model that the library
holds, as it does with chat models, and copy it again later.

## Using the New image page

Choose **Make an image** in the **＋** menu in Chat (a card offers **Make it** or **More settings…**, which opens this page with your text filled in), or press Ctrl+K and type "image". Type a prompt, choose a model, a size and
how many pictures, then **Generate**. **Change options** adds steps, cfg, a seed and a negative prompt. Running
generations show the node and the step; **Stop** cancels them. Finished ones appear under **Results** with
Download, **Variations** (same settings, new seeds), **Use prompt**, **Keep** (never deleted automatically),
**Retry failed** and Delete; older ones sit in a compact grid. **Image and video models** at the bottom lists the models
of the kind chosen above (Image or Video), their license and which nodes they fit, and downloads one to a node of your choice. A model with a restricted
license asks for an accept click first. **Settings → Images** sets how long (default 30 days)
and how much (default 5 GB) to keep. The **search box** above the results finds pictures by prompt, negative
prompt, model, source or exact seed, among everything still kept (up to 500).

**Priority over coding tasks.** A node that is rendering a picture or clip is not given coding calls until it
finishes (the renderer and llama-server would compete for its memory). While it still downloads the image model it
answers chats and coding calls; the picture then waits for the answers being written. *Settings → Images*
also has *Hold back new images and clips while a coding task is working*, off by default: with it on, nothing
new starts rendering while any task is planning, writing, testing or fixing; renders already running are
never interrupted. (The *Allow the image API* tick on the same card was not being saved before; it is now.)
The page was checked in a headless browser against stand-in data only.

**Which node makes a picture.** A free node that has the model, with a graphics card first. While that node is busy, the
picture waits for it, for up to 5 minutes, before it goes to a node that has to download the model or use its processor.
A node that has just gone offline, for an update say, is waited for in the same way, for about 2 minutes.
It does not wait while a game runs there. A node on which the picture program does not start or crashes is left out
([troubleshooting](troubleshooting.md)).

## The OpenAI-style image API

Off by default. Turn it on under **Settings → Images** ("Allow the image API"), and make an API
token with **Chat and images** chosen (or use a full-access token). A chat-only token is refused.

```sh
curl -sk https://192.0.2.10:8443/v1/images/generations \
  -H "Authorization: Bearer opt_..." -H "Content-Type: application/json" \
  -d '{"model":"flux1-schnell-q8","prompt":"a stone outpost at dusk","n":2,"size":"1024x1024"}'
```

`model` is an id from `GET /v1/models` (image models are listed while the API is on), `n` is 1 to 16,
`size` is `WxH`, and `response_format` is `b64_json` (default) or `url` (a `/v1/images/files/...` link that needs
the same token). Extras: `seed`, `steps`, `negative_prompt`. The call waits until the pictures are done (up to
15 minutes) and cancels them if the client disconnects. The pictures also appear on the New image page, marked
with the token's name, and follow the same retention rules. `/v1/images/edits` is not built.
**Untested** with real clients (Open WebUI, the OpenAI SDKs) and real nodes.

## Video

The **Video** switch on the New image page makes short clips with the same machinery. The smallest model is
**Wan 2.1 text-to-video 1.3B**; [the list](#the-models) has the larger ones. Pick a size (the page starts from the
model's own), a length (1, 2, 4 or 5 seconds, at the model's own 16 or 24 frames a second) and one or two clips. A clip takes minutes, not seconds, and uses one node for the whole
time; the page shows how long it has been working (sd-server reports no step progress for video). Clips play in
the page, with Download, Keep and the rest as for pictures, and follow the same retention rules. The node asks
sd-server for WebM and falls back to AVI if that build has no WebM support. A longer clip needs more memory, so
the fit check on the Models list and the "no node can run it" message take the length into account. That message (for
pictures too) names every node with its reason: paused, offline, not enough memory, or no picture program for it.

Video is not part of the OpenAI-style API (`/v1/images/generations` refuses video models). It needs nodes on this
version or newer (`node.video`). **Untested:** all of it on graphics cards and on real nodes. The memory numbers for clips are
rough guesses.

Versions before this one started the video server with `-M vid_gen`, which current `sd-server` builds refuse, so no clip could
be made with them: update the node. `OUTPOST_SD_VIDEO_ARGS` on a node adds arguments of your own when a video model starts.

**Picture server key.** When the node's `sd-server` build supports `--api-key-file` (the node asks the binary's own
`-h` text), the node starts it with a random key kept in a short-lived file that is deleted once the server answers, and
sends the key with every request, so a command in the exec sandbox on the same machine cannot call the server on
127.0.0.1. Older builds have no key option; there the earlier rule still holds (no commands on a node while its picture
server runs unless the sandbox is strict). Untested against a real sd-server that has the option.
