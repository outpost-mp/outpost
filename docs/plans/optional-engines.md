# Optional engines: vLLM and Strata

Plan, 2026-12-11. Nothing here is built yet. llama.cpp stays the default and the only engine a new
install ever sees; everything below is opt-in per node.

## Why

Outpost runs every model through llama.cpp's `llama-server`. That is the right default: it runs on CPUs,
Vulkan, CUDA and Metal, reads GGUF, and is one small download. Two groups of users ask for something else:

- People with **large NVIDIA (or AMD Instinct / big Radeon) cards serving several people at once** want vLLM,
  which batches many requests on one GPU far better than llama.cpp does.
- People with **a gaming card (12 to 24 GB) and a lot of RAM** ask about Strata, which runs a few very large
  mixture-of-experts models by keeping the busiest experts on the card and the rest in RAM.

Neither replaces llama.cpp, and neither can be compiled into the Outpost binary. The plan is one small
engine layer on the node that both plug into, built in stages so each stage is useful alone.

## What was checked (2026-12-11)

### vLLM 0.35.0 (released 2026-12-08, Apache-2.0)

| Topic | Finding |
| --- | --- |
| Systems | Linux only. "vLLM does not support Windows natively" (WSL or forks). Wheels: manylinux x86-64 and arm64, about 215 MB each, plus PyTorch and CUDA libraries (several GB in total). Apple Silicon only through a separate community plugin. |
| Python | 3.11 to 3.14. The docs recommend `uv`: `uv venv --python 3.12 --seed --managed-python`, then `uv pip install vllm --torch-backend=auto`, then `vllm download-kernels`. |
| NVIDIA | Compute capability 7.5 or higher (RTX 20 series, T4 and newer). Release wheels are built for CUDA 13.2; CUDA 13 needs driver 580 or newer. |
| AMD | ROCm 6.3 or newer; prebuilt ROCm wheels and the `vllm/vllm-openai-rocm` image exist (MI200/300/350, some RX 7900 / 9000 and Ryzen AI parts). The doc page contradicts itself on which Python the ROCm wheels need. |
| Intel | "Basic" support for Arc and data-centre GPUs, nightly wheels. |
| Containers | `vllm/vllm-openai:<version>` (needs Docker or Podman plus the NVIDIA Container Toolkit, `--ipc=host`). |
| Models | Hugging Face folders (safetensors), including AWQ, GPTQ, FP8 and similar quantised repos. **GGUF is "highly experimental and under-optimized"**: one file only, and it wants the base model's tokenizer from Hugging Face. Outpost's GGUF library is therefore not usable with vLLM in practice. |
| API | OpenAI-compatible (`/v1/chat/completions`, `/v1/models`, `/health`, `/metrics`), key by `--api-key` or `VLLM_API_KEY`. 0.35.0 fixed an API-key bypass with unusual `--root-path` values, so old versions must not be used. |
| Memory | It takes the GPU: after loading it sizes its KV cache from all memory that is free (`--gpu-memory-utilization`, default 1.0 on CUDA and ROCm, a hard cap when set). It measures once, so anything else that later wants that GPU fails. `--kv-cache-memory` skips the measuring for a faster start. |
| Several GPUs | `--tensor-parallel-size N` on one machine. Several machines need Ray; not planned here. |
| Prompt reuse | Automatic prefix caching is on by default, in GPU memory only. There is no per-conversation save and restore to disk like llama.cpp's slots. |
| Start-up | Slow next to llama-server: Python imports, weight load, graph capture and warm-up. Tens of seconds to minutes. |
| Churn | A release every two to three weeks, each with removed flags and models (0.35.0 removed four flags and several model families, and moved the images to Python 3.14). |
| Telemetry | Usage statistics are sent by default; `VLLM_NO_USAGE_STATS=1` and `DO_NOT_TRACK=1` turn them off. |

### Strata (github.com/Niko1221/Strata, MIT, app 0.2.29)

This is the inference engine, not `ro99/strata` or `mihailtd/strata`. It has changed a lot since it was last
looked at on 2026-11-27 (then 0.2.16, in effect one model family).

| Topic | Finding |
| --- | --- |
| Models | Five families now: Qwen4-35B-A3B, Qwen3.8-Flash-Next, Tencent Hy4-Flash, Qwen3.6-35B-A3B (and Ornith 1.5), Inkling 2 Mini. All mixture-of-experts. Dense models and other architectures do not run. |
| Formats | Its own `.strata` packs, selected GGUF files (ISTA-DASLab, Unsloth and others), and official safetensors. `--model-path` uses files already on disk without copying them. |
| Hardware | NVIDIA RTX 20 to 50 (driver 580 or newer for the CUDA 13 engine; older cards use a CUDA 12 engine), AMD RX 7000 / 9000 and Strix Halo (HIP), Intel Arc on Linux, Apple Silicon on macOS 15 or newer. **No CPU-only mode and no Intel Mac.** Needs a lot of RAM: "RAM is at least the experts plus about 10 GB". |
| Install | Desktop app (Windows, Linux AppImage, Mac dmg), or a terminal install script that brings its own Python and downloads a per-GPU engine, "checks its signature and test-starts it". Also images at `ghcr.io/niko1221/strata:<version>-<flavor>`. `strata update` and `strata components rollback` exist. |
| Headless | `strata launch --family F --model M --yes --no-tui` downloads, serves and returns; `--status`, `--stop`, `--port`, `--api-key-env`, `--context`, `--parallel` (1 to 64 by family; Hy4-Flash answers one request at a time). The server is not a child of the command that started it. |
| API | OpenAI- and Anthropic-compatible on `127.0.0.1:8080` by default, `/metrics`, key required unless `--no-api-key`. |
| Speed | A third-party test (RTX 4090 capped to 12 GB): 32.4 against 22.9 tok/s for llama.cpp on Qwen3.8-Flash-Next IQ3_S, and about four times faster prompt reading. On a Mac it beat llama.cpp only with speculative decoding on. |
| Caveats | Speed features (expert skipping, faster routing) change the output: with both on only 4 of 20 answers matched llama.cpp word for word. Defaults change between versions. More RAM use than llama.cpp. The app's coding agent "has not had an independent security audit". Thirteen app versions in three weeks. |

## Recommendation

**vLLM: yes, as an optional engine, in two steps.** First let a node attach to a vLLM server the owner
runs (stage 1). Then let Outpost install and manage vLLM itself on eligible Linux GPU nodes (stages 2 and 3).
Managed vLLM is offered only on Linux with an NVIDIA GPU of 16 GB or more and driver 580 or newer; AMD ROCm
comes later, marked experimental, because nobody on the project can try it.

**Strata: attach only, for now.** Stage 1 covers it completely: the owner installs Strata, runs
`strata launch`, and the Outpost node uses that server. A managed Strata is **not** recommended yet: it runs
five model families, ships about four versions a week, changes defaults between them, has its own downloader
and model preparation that Outpost would have to drive blind, and its fast modes trade answer quality in ways
Outpost's fit and speed estimates know nothing about. Revisit when its release pace settles. Strata is
worth a lab try all the same: the lab's GPU node (8 GB card, 128 GB RAM) matches what its Hy4-Flash packs are
made for, and the M1 Mac mini meets its stated minimum.

## Design

### The engine layer (node)

Today the node holds one `llamaMgr` (`cmd/outpost/node_llama.go`) and calls it directly from about 44
places. Chat already goes through `POST /v1/chat/completions`, which vLLM and Strata both serve. The layer:

```go
// engine is one way a node answers chat requests. llama.cpp is always present.
type engine interface {
    id() string                     // "llama", "external", "vllm"
    info() EngineInfo               // version, state, served model, what it can do
    chat(ctx, spec, emit, prog, tool) (*InferenceOutput, *ErrInfo)
    served() []string               // model names it answers for right now
}
```

- `llamaMgr` keeps every llama.cpp-only feature (pooling, idle unload, GPU yield, speed checks, slot cache,
  drafts, MoE split). It is not rewritten; it gains the three small methods.
- A shared `openaiChat` function holds the streaming client that vLLM, Strata and any other
  OpenAI-compatible server need. It sends only standard fields plus the ones the engine says it accepts.
- `runInference` picks the engine by the model name in the job: the engine whose `served()` has it, else llama.
- One model at a time per GPU stays the rule. A managed vLLM claims its GPUs; llama.cpp, image generation and
  the speed checks treat those GPUs as taken while it runs.

### Protocol (additive, no version bump)

- `Hello.Engines []EngineInfo` (`omitempty`) and node feature `"engines"`. An older controller ignores the
  field; an older node never sends it.
- `EngineInfo{ID, Label, Version, State, Models []string, Eligible bool, Why string, Caps []string}`. `Caps`
  are things the controller must not assume: `prompt_progress`, `slot_cache`, `pooling`, `tools`, `vision`.
- Stage 2 adds `engine.install`, `engine.remove` and an `Engine` field on `ModelLoad` (empty means llama.cpp).

### Stage 1: attach to a server the owner runs ("external engine")

**Built 2026-12-11**, with these differences from the text below: the command is `outpost engine attach`
(not `outpost node engine attach`); the node offers one of the server's models, not all of them, because the
controller is built around one model per node; attaching unloads the node's own llama.cpp model and blocks
new loads until detach; the node reports the attachment in its heartbeat (`Heartbeat.Engine`) instead of
`Hello.Engines`, which waits for stage 2; and there is no `engine` interface yet, only a shared stream reader
(`readChatStream`) used by llama-server and the attached server. User guide: [../cluster.md](../cluster.md).

- Set **on the node, by the machine's owner**, not from the web UI:
  `outpost node engine attach --url http://127.0.0.1:8000 --key-file /path/to/key [--label vLLM]` and
  `outpost node engine detach`. Stored in the node's data folder; the key is read from the file each time and
  never sent to the controller.
- Only loopback addresses are accepted unless `--allow-remote` is given on that command. The controller can
  never make a node call an address of its choosing.
- The node polls `GET /v1/models` (30 s) and reports the names. The controller lists them as models that are
  loaded on that node, labelled with the engine, and routes chat and task work to them by name like any loaded
  model. They are not in the library: Outpost cannot load, unload, move or delete them.
- Missing on these models, and shown as such: reading-progress bar, context fit estimate, prompt-cache
  figures, pooling, idle unload, encrypted cache offload, Pick best.
- What the external server logs or keeps is outside Outpost's control; the docs say so next to the command
  (the "nodes keep no job data" rule covers what Outpost itself writes).
- Fully testable on the stub rig: the fake llama-server already speaks this API.

### Stage 2: managed vLLM runtime

**Back end built 2026-12-11** (`cmd/outpost/node_vllm.go`, `controller_vllm.go`), with no web UI yet and no
way to add a folder model to the library (that is stage 3), so nobody can reach it by accident. Differences
from the text below: `uv` is the tool Outpost could already install on a node, and the install message carries
it for a node that has none; the environment is built in its final folder and counts as installed only once
`installed.json` is written (a virtual environment cannot be moved); the newest earlier version is kept and
older ones are removed; `vllm download-kernels` failing does not fail the install; vLLM is **not** restarted
when it exits (start-up takes minutes and the usual cause is memory); `--tensor-parallel-size` is not set yet,
so a model must fit one card's share; no extra arguments are passed through from the controller at all; the
controller refuses a load when the weights plus 2 GB do not fit in 92% of the largest NVIDIA card. Automatic
placement, Pick best and chat's model switching leave a node alone while it serves a vLLM model. The node installs only the version its own Outpost pins, never one a controller names. `vllm serve` gets
`--load-format safetensors`, so pickle weights are never read. While a vLLM model is loaded the node does not
sleep when idle, makes no pictures, and its picture, embedding and speech servers are stopped at the load.
Not done yet: a locked package list with hashes, running vLLM as an unprivileged account, checking whether
vLLM's key covers every route it serves on 127.0.0.1. Routes:
`POST /api/nodes/{id}/engine`, `DELETE /api/nodes/{id}/engine/{engine}` (admins only).

**Changed 2026-12-11, after the owner's notes on the mockup** (web UI built: Engine line and vLLM model box
in `web/nodes.js`, folder models in `web/models.js`): the version is no longer pinned to the Outpost release.
The controller asks PyPI for the newest final version (`OUTPOST_PYPI_URL` redirects that for tests), an admin
chooses Update, the node installs it beside the one in use and goes back by itself when the new one does not
start a model. The node refuses a version older than the one Outpost was checked against. Idle unload works
for vLLM but is off unless turned on per node (`NodeSettings.EngineIdle`). `--tensor-parallel-size` is set
when a model needs 2, 4 or 8 equal cards. Attach also has a form in the web UI (admins, same-machine addresses
only; `POST` and `DELETE /api/nodes/{id}/attach`, `POST /api/engines/{engine}/check`).

Same shape as the llama.cpp and stable-diffusion.cpp runtimes (`node_runtime.go`, `node_sd.go`).

- **Install without new dependencies on the node:** the controller fetches the `uv` binary (one static file,
  checksum from its GitHub release) and serves it like a llama.cpp build. The node then runs, in
  `<data>/engines/vllm/<version>/`: `uv venv --managed-python`, `uv pip install vllm==<pinned>
  --torch-backend=auto`, `vllm download-kernels`. Nothing is installed system-wide and nothing needs root
  beyond what the node already has. Removing the engine is deleting that folder.
- **Honest limits:** the node needs internet for this (PyPI and the PyTorch index, about 8 to 10 GB), and the
  packages are trusted at PyPI's level; Outpost pins the vLLM version but cannot pin every dependency by
  checksum. This is weaker than llama.cpp builds, which the controller verifies. A locked requirements file
  with hashes per vLLM version is the follow-up if the engine sees use.
- **Version:** one pinned vLLM version per Outpost release (like the settled llama.cpp build), never "latest".
  A new version installs beside the old one, is test-started (`vllm --version`, then a real start), and only
  then becomes current; the previous folder is kept for rollback.
- **Eligible:** Linux, x86-64 or arm64, NVIDIA GPU with 16 GB or more, driver 580 or newer, 20 GB free disk.
  Otherwise the node reports why not, and the UI shows that reason instead of an Install button.
- **Process:** `vllm serve <model folder> --host 127.0.0.1 --port <free> --served-model-name <name>` with
  the key in `VLLM_API_KEY` (never on the command line), `VLLM_NO_USAGE_STATS=1`, `DO_NOT_TRACK=1`,
  `HF_HUB_OFFLINE=1` (it never downloads on its own), and never `--trust-remote-code`. Supervised with the
  same single-`Wait` pattern as `llamaMgr`; ready when `/health` answers, with a 15 minute limit.
- **Memory:** `--gpu-memory-utilization` is computed from the node's keep-free reserve; `--max-model-len`
  from the chosen context; `--tensor-parallel-size` when the model needs more than one of the node's GPUs.
- **No idle unload by default** (start-up is slow); Unload stays a button.

### Stage 3: models for vLLM

**Built 2026-12-11** without the built-in list: the repo names could not be checked from the build machine,
so the admin types a repo name and the controller picks the files (`hfFolderFiles` in `controller_vllm.go`).
Folder models are left out of every automatic chooser (`loadOptionsTarget`) and are loaded by hand.

- `ModelRec.Format`: `""` (GGUF) or `"hf"` (a Hugging Face folder: config, tokenizer, safetensors). The
  existing direct download (`model.fetch`, per-file checksums, pause and resume, storage limit) carries it; the
  files land in the node's models folder, not in a hidden Hugging Face cache, so disk use stays visible.
- A short built-in list of vLLM models (AWQ or FP8 quantised, with the tool-call parser each needs), separate
  from the GGUF catalog. A model's format decides its engine; there is no engine picker.
- Fit: weights plus a KV-cache floor must fit in VRAM. vLLM has no CPU spill, so "almost fits" is a refusal.
- Controller-stored copies of `hf` models are left out at first (direct download only).

### How the rest of Outpost treats a non-llama engine

| Area | Behaviour |
| --- | --- |
| Routing, tasks, chat | By model name, unchanged. Speed is measured from real answers, as today. |
| Parallel work | vLLM and Strata answer several requests at once; the node's job limit for that engine comes from the engine (`--max-num-seqs`), not the llama.cpp slot count. |
| Pooling | Not supported. A pooled load never picks these nodes. |
| Encrypted KV cache offload | llama.cpp only: it depends on slot save and restore. The engine reports no `slot_cache`, so the controller skips it; vLLM's own prefix cache still helps within a session. |
| Embeddings, rerank, speech, images | Stay on llama.cpp and stable-diffusion.cpp. While a managed vLLM holds a GPU they run on CPU or another node. |
| Exec sandbox | Unchanged; the engine's key stays out of reach of sandboxed commands, as with llama-server. |
| Outpost updates and rollback | The binary is unchanged in size and shape. Engine folders survive an update; an Outpost rollback keeps using the engine version that Outpost version pinned if it is still on disk. |
| Nodes page | One "Engine" line in a node's details (state, version, model), Install or Remove where eligible, and the reason where not. Needs a mockup before it is built. |
| Windows, macOS | No managed vLLM. Attach (stage 1) works anywhere a server runs. |

## Stages

1. **Engine layer and attach.** Interface, `Hello.Engines`, `outpost node engine attach`, routing by served
   name, docs, stub-rig test. No UI beyond the engine label on a loaded model.
2. **Managed vLLM runtime.** `uv` through the controller, install, supervise, remove, eligibility. Mockup for
   the Nodes page first.
3. **vLLM models.** `hf` format, short catalog, fit check, load dialog.
4. **Later, only on demand:** AMD ROCm, container mode (`vllm/vllm-openai`), hash-locked installs, managed Strata.

## Untested, and what can be tried

Nothing here can be tried at its intended scale: the project has no 16 GB or larger NVIDIA card on Linux, no
ROCm card and no multi-GPU machine. What the lab can do is a smoke test: the 8 GB GPU node meets vLLM's
minimum (RTX 20 series) for a small model through attach, and Strata's stated minimums for the GPU node and
the M1 Mac mini. Stage 2's installer can be unit-tested with a stub `uv`, not with a real 10 GB install in CI.

## Dropped from this plan

- vLLM as the default or only engine (Linux and GPU only; no GGUF).
- Bundling Python or any engine in the binary.
- vLLM across several machines (Ray).
- Running Outpost's GGUF files through vLLM.
- A general plugin system for engines (dropped earlier under "plugins"): the layer is internal Go code.
