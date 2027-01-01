# Models: picking, adding and loading

Which model fits which machine, the Models page, and loading a model on a node. If this is your first
cluster, [Getting started](getting-started.md) walks through loading a first model; this page is the reference.

Part of the [Outpost user guide](USER-GUIDE.md).

## Which model to pick

The **Models** page sizes every built-in model against your nodes and lists the ones
that fit first, so you rarely need this list. Roughly, by the memory a model can use (VRAM on a GPU, RAM on a
CPU node, unified memory on an Apple Silicon Mac):

- **2 GB:** *Qwen3.5 0.8B* (chat, reads images), *Qwen2.5-Coder 0.5B* (code), *Nomic Embed* or *Qwen3 Embedding 0.6B* (embeddings). Context is kept to 4096 so they fit.
- **4 GB:** *Qwen3.5 2B* (chat and small scripts; the suggested pick), *Qwen2.5-Coder 3B* (code; no longer suggested but still loadable).
- **6 to 8 GB:** *Qwen3.5 4B*, *Gemma 4 E2B*, *Gemma 4 E4B*.
- **8 to 12 GB:** *Qwen3.5 9B* (the default small worker; it fits an 8 GB card), *Gemma 4 12B*, *Qwen2.5-Coder 7B* (no longer suggested).
- **12 to 16 GB:** *gpt-oss 20B* (fast, a good local planner), *Qwen3.5 9B Q8_0*, *Devstral Small 2 24B*, *Qwen2.5-Coder 14B* (no longer suggested).
- **16 GB GPU with RAM offload, or 24 to 32 GB:** *Qwen3-Coder 30B-A3B*, *Qwen3.6 35B-A3B*, *Gemma 4 26B-A4B*,
  *Qwen3.6 27B* (no longer suggested), *Qwen3.8 27B*, *Gemma 4 31B*, *Muse Glimmer 1.5 30B* (the 3-bit build fits a 16 GB card, Meta's 4-bit one wants 24 GB); from 32 GB also *Qwen4 35B-A3B*, *Nemotron Cascade-3 30B-A3B* and *Flint 1.1*.
- **64 GB and more** (large-RAM CPU servers): *Qwen3-Coder-Next 80B-A3B*, *gpt-oss 120B* (80 GB),
  *Qwen3.5 122B-A10B* (96 GB).
- **128 GB and more:** *Hy4.1 Flash* and *DeepSeek V4.1 Flash 1214* (the DeepSeek 1017 builds stay, but are no longer suggested); from 256 GB also *NemoChonk Flash 422B*.

Mixture-of-experts models (names with A3B, A4B or A10B, and gpt-oss) read only a few billion weights per token,
so they run much faster on a CPU than their size suggests. Models marked **Vision** read images: their vision
projector file (`mmproj`) is downloaded with them and passed to llama-server automatically. When the model runs on the processor (a node without a usable graphics
card, a card measured slower than the processor, or **GPU layers** 0), the picture part runs there too
(`--no-mmproj-offload`): an old card can crash on it. Add `--mmproj-offload` to the model's extra arguments to
put it on the card anyway. Most of the newer
models (Qwen3.5, Qwen3.6, Qwen3.8, Gemma 4, gpt-oss) need a current llama.cpp build. Outpost knows which llama.cpp build each kind of model needs, and
keeps that in mind for every node: see [When a model needs a newer llama.cpp](#when-a-model-needs-a-newer-llamacpp). When you add a model, choose where it lives:
- **Add · nodes download** (default): each node downloads it from Hugging Face when you load it.
  Uses no space on the controller; nodes need internet access.
- **Store on controller:** downloaded once to the controller and copied to nodes over your
  network. Uses controller space; nodes need no internet.


You can switch later: **Free controller space** or **Store on controller** on the library row. While a model is being
stored, nodes that already have it can still load it. If the controller cannot download it (its disk is too small, for
example), the model goes back to being downloaded by the nodes and you get a notification that says why.

**The same name again.** Removing a model from the library leaves the copies on the nodes. When you then add another
file under that name, a node that still has the old one replaces it when you load the model there yourself (the Load
button, `/load` in a chat, the command line). If the old one is loaded there or set to reload, unload it first, and if the
new file would not fit on the node's disk even without it, nothing is deleted: the load says so in both cases. Loads that
Outpost starts by itself (a chat on Auto, an API request, a role, a task) never delete the old file, because it may be the
only copy: they use another node, or say that the node has another file under this name.

### When a model needs a newer llama.cpp

A new kind of model loads only in a llama.cpp build that knows it, and its picture part can need a newer one still.
Muse Glimmer 1.5 30B answers from build b10353 on, and reads pictures from b13489 on.

Most nodes get the newest llama.cpp when such a model is loaded on them. Two cannot: a node on one of Outpost's
compatible builds (older CPUs and systems; they come out about once a week, named like `v1.2.0`), and every node while
a build is pinned in Settings. For those, Outpost says it before anything is downloaded:

- A node whose llama.cpp cannot load the model at all is not offered it, is not picked for it, and a load is refused
  with the build it needs. The model's rating lists the node with the reason.
- A node that can load it, but not its pictures, is offered it with "no pictures on this node".
- The **Load model** dialog says either of these under the chosen model.

If only the picture part fails to load for any other reason, the node loads the model without pictures, says why in
its details, and shows **no pictures** beside the model. Messages with pictures go to other nodes. A version Outpost
does not know yet never blocks anything.

## The Models page

**Store all on controller** (above the library, shown while any model is downloaded by nodes) does the same for every
such model at once, after a confirm that shows the total size and the controller's free space; with a network folder
marked *Download here* they go into that folder instead. vLLM folder models and models from a web address or an upload
are left as they are.

At the top, a box shows where models are kept: the controller's disk and each network folder, with the number and size of the models there, the free space, and a bar (blue for these models, gray for other files). **Nodes download** counts the models that are not stored here. While something downloads, it also shows the total speed with a short history, what is left and about how long it takes. If Hugging Face warns that the account is near or past its 30-day download limit, or refuses with *egress limit reached*, the box says so for a day (downloads by the controller only, not those a node makes).

The library lists 25 models a page. Search it, pick **Downloading**, **Network folder**, **Controller**, **Nodes download** or **Problems**, or one type. Click a column heading to sort; the choice is kept in this browser. Sorted by **Model**, downloads and failed models come first.

Each row shows the model, how well it **Runs**, its size, where it is stored and which nodes hold a copy, and when it was last used. **Load…** is the one button; everything else is under **⋯**, including **Strength** (used to send
hard subtasks to the strongest model) and the model's repository (and, for a model from the catalog, its license). Drag the edge of a column heading to resize it; the
widths are kept in this browser, and double-clicking an edge goes back to automatic widths.

**Model type.** A model is a chat model or one of four helpers: **Embedding**, **Reranker**, **Speech to text** or **Routing** (a decision model). For a model from **Suggested** the catalog knows. For any other, Outpost goes by words in the name, and you can say otherwise: **Type** next to the buttons under **Hugging Face**, **Web address** and **Upload**, or later under **⋯ → Type** on the library row (also for models found on a disk). Leave it on **Auto** unless the guess is wrong. Only chat models can be picked for chats and tasks; a helper is used by itself for its own job.

**Licenses.** Each row under **Suggested** names the model's license after what it is for. Read it before you rely on a model: some limit commercial use.

**Download models from.** Settings → Models → Model copies on the controller → *Advanced: keep the controller's copy, download address* replaces `huggingface.co` for the controller and every node (a mirror, a caching proxy, a copy inside your company). Empty keeps Hugging Face. The address must serve the same API and file paths as Hugging Face. Your Hugging Face token is only sent to huggingface.co, never to the address you set, so a gated model cannot be fetched through a mirror that does not serve it openly. Downloads are still checked against the SHA-256 the server publishes. The address is yours to trust: whatever it serves ends up on your nodes. ModelScope has a different API and is not supported. Nodes on an older version refuse a mirror address until updated. The model catalog needs no mirror: the controller keeps the last good catalog it verified in its data folder.

**Download speed.** Outpost fetches a big file over up to 16 connections at once and shares them between the downloads that are running, so a fast internet line is used well; on a slow line, or with a server that allows only a few connections, it uses fewer by itself. The pieces wait in memory until they are written in order (at most 256 MB for all downloads together, less on a machine with under 8 GB). There is nothing to set. After that the limit is usually how fast the disk or network folder takes the data. This also holds for models that nodes download themselves.

**Pause and resume.** A controller download has **Pause** on its library row; the partial file stays and **Resume** continues from it, also after the controller restarts (a download that was running then comes back as *paused*). A model a node is downloading for a load shows **Pause** on that node's progress line; **Resume** there loads the model again and the node continues from its partial files. A node on an older version ignores Pause and finishes the download. If the file at the address was replaced in the meantime (the server gives it another ETag or date), the download starts again from the beginning, so two versions are never joined. A server that names no version cannot be checked this way; give a SHA-256 there. Model names that differ only in capitals are refused, because Windows and macOS would put both in one folder.

**Last used and Clean up.** The Models library has a **Last used** column: *now* while a node has the model loaded, otherwise when a node last had it loaded (*never* if none has since Outpost began keeping track, which starts when you update to this version). **Clean up…** above the library opens one list for the whole cluster: pick 7, 14, 30 or 90 days and it shows, per place (the controller, then each online node), the copies of models that place has not loaded for that long and the space each frees. Nothing is deleted until you press Delete. Pinned models, models loaded now or set to load after a restart, and any copy that may be the only one (uploads, web-address downloads, models found on a disk or in a network folder) are never listed. Embedding, speech, reranker and decision models are never listed either (they run only when needed, so *not loaded* does not mean unused; their Last used time is the last request they answered), and a node refuses to delete a model while one of these helper servers or the image server is running with it. A node's copy is not listed while the model's network folder is offline, or when it is another file that only has the same name (from a model that was removed from the library). In Local-only mode nothing can be downloaded again, so the controller's copies are not listed, and a node's copy only when the controller stores the model. A copy that was deleted from a node and copied back counts as new. On the controller it frees the copy of a Hugging Face model (like *Free controller space*): the model stays in the library and nodes download it when they need it. A node's own *Clean up…* on the Nodes page still deletes any of its models by hand. Right after an update every model counts as used on the day tracking began, so nothing shows as unused until the chosen number of days has passed.

**File names.** A model with two files whose names differ only in capital letters (`Model.gguf` and `model.gguf`) cannot be added, because on a Mac or Windows one file would replace the other. Rename one of them first.

**File checks.** Once a model is ready (downloaded, uploaded, added from a disk or a network folder) the controller reads its files' headers in the background. The model can be used right away; the check never blocks or removes it. If something looks odd, an amber **⚠** (file warning) appears next to the model's name on the Models page; open it to read what was found: a GGUF header llama.cpp cannot read, a file shorter than its header says (cut short while copying), or a chat template that contains a web address, reaches into Python internals, hides text with invisible characters, gives the model orders such as "ignore previous instructions", or is unusually long. For Hugging Face folder models (vLLM) the template in `tokenizer_config.json`, `chat_template.json` or `chat_template.jinja` is checked. Models already in the library are checked once after an update, and again whenever their files change. Hugging Face downloads are also compared with the SHA-256 Hugging Face publishes while they download; a file that does not match is removed and the download fails, as before. A model found on a node's disk is not checked (its files are not on the controller). A file that cannot be opened or read (a network folder that is not mounted yet, or has stopped answering for two minutes) gives no warning: the check is tried again when the folder is back (at most once an hour) and at the next start. These are warnings: a template with a link can be harmless, so read it and decide.

**Add from a web address.** *Add a model → Web address* (Models page) takes a direct link to a `.gguf` file from any website. **Check** asks the server for the first bytes only and shows the file name, size and how it fits your nodes; for a split model give the link to part 1 and the other parts are found. An optional SHA-256 is checked after the download. Only `http://` and `https://` links without a password work. The controller refuses addresses on this machine or your local network (and redirects to them) unless you tick *Allow addresses on my local network*. The model is downloaded to the controller, and nodes copy it from there. It has no Hugging Face source, so *Free controller space* and *Release to a node* are not offered for it.

**Upload a model.** *Add a model → Upload* (Models page) sends one or more `.gguf` files from your computer to the controller in 32 MB pieces. The controller keeps what has arrived, so after a dropped connection, a reload or a controller restart you choose the same files again and it continues. Choose all parts of a split model at once, and the `mmproj` file for a vision model. Each file must start with `GGUF`; its SHA-256 is recorded. An uploaded model behaves like any controller-stored model, except that it cannot be released or freed (the controller's copy is the only copy; remove the model to delete it). A reverse proxy in front of the controller must allow request bodies of at least 64 MB.

**Only load manually.** Each chat model in the library has **Only load manually** in its ⋯ menu; the *Manual* tag shows on the row while it is on. Outpost then never loads the model by itself: not for a chat on Auto, a role that is kept ready, *Pick best*, a second copy of a busy model, a task that picks its models, or a request on the outside APIs that names it while no node has it loaded (that request is refused with the reason). While somebody has it loaded, Auto passes over it as well, also when an advisor on Auto looks for a second opinion: it answers only when a person picks the model, or the node it runs on, by name in a chat or task, or a request names it. If it is the only model that is ready, Auto says so instead of answering. **Load…**, "load X" in a chat and **Undo** work as always, and a node that restarts loads it again if that is what somebody had loaded there. The option is on from the start for models whose name, repository or file says *abliterated*, *obliterated*, *uncensored* or *heretic*, and off for all others; an admin can change it for any model. A role under Ready models cannot use such a model until the option is off.

**Pinned models and models found on a disk.** A **pinned** model is never removed from a node by the automatic clean-up that frees disk space there (disk full, or a node's storage limit). Only you pin: **Pin** in a library row's ⋯ menu, or adopting files found on a disk (see below; those may be the only copy). The *Pinned* tag shows on the row and **Unpin** lets a node reclaim it again. Everything else, whether you added it from the catalog, Hugging Face, a web address or an upload, or Outpost placed it, is not pinned: when a node needs room it removes the copies of unpinned models it is not using, least recently used first, and only after those the oldest encrypted chat caches. A removed copy is fetched again the next time the model is loaded there; the library entry stays. (For one day of builds in December 2026 every model added by hand, and every older one, was pinned by rule. Those pins are dropped at the first start of a newer version; pin again the ones you want kept.) Above the library, *Found on a disk, not in the library* lists GGUF files that were copied by hand into the controller's `models` folder or a node's: **Add to library** checks their SHA-256 and keeps them (on a node, it writes the manifest there; nothing is copied or deleted). A model found on a node is held by that node only; other nodes copy it from there over the network. Loose files are moved into a folder named after the model. The loose parts of a split model (`…-00001-of-00003.gguf`) are listed as one model once every part is there, and are moved together. A folder with an unfinished download (`.part`) is not offered. Files, and folders in the `models` folder, whose names hold anything but English letters, digits, `.`, `-` and `_` (a space, for example) are not listed either: rename them first. A file that is still being copied to a node is refused until the copy is complete: a file written to in the last 30 seconds is watched for that long first, and one shorter than its own header says is not taken.

**Sampler settings.** A library row's **Sampler settings…** sets temperature, top-p, top-k and min-p for that model. They apply to chat and `/v1` requests that send no value of their own; anything a request sends wins, and an empty box falls to what the model's own file says (many GGUF files carry the maker's recommended temperature, top-p and top-k), then to the model family's default. A call that asks a thinking model not to think skips the file's values and keeps the family's non-thinking ones. A row with settings shows *Custom sampling*. Nodes on an older version apply only temperature and top-p.

**The rating.** Library rows, the catalog and Hugging Face file lists show five bars for how well a model runs
on your best online node:

| Bars | Word | Meaning |
| --- | --- | --- |
| 5 | **Fast** | fits in graphics memory, or about 20 tokens/s or more |
| 4 | **Good** | about 8 tokens/s or more |
| 3 | **Usable** | about 4 to 8 tokens/s |
| 2 | **Slow** | about 2 to 4 tokens/s |
| 1 | **Very slow** | under 2 tokens/s |
| 0 | **Too big** | does not fit |

Press the bars to see every node, best first, with the expected speed and a **Load** button; nodes that cannot hold
the model share one line. A speed measured on a node with that very model is used where there is one; the rest is
estimated. It is an
estimate: the weights plus the context cache at the suggested context size, worked out from the model file's own header
(a rough figure until the header has been read). Parts of a model that never go to a graphics card (the word table, and the big lookup tables of
Qwen4, DeepSeek V4.1 and the small Gemma 4 models) are counted as system RAM, or not at all when llama.cpp reads them from disk.
Long help paragraphs show two lines with a **More** link.

**What would unlock more** (a closed card above Add a model) lists the next few built-in models that are bigger than anything your nodes already run well, and says what is missing: about N GB more RAM in a named node would let a model run (slowly, from memory), or about N GB of GPU memory would run it fully on a GPU. It is advice only, worked out from model sizes and node memory with the same estimates as the rating; it does not measure or promise speed. Apple Silicon nodes get no GPU hint because their memory is shared. It is hidden when there is nothing bigger to suggest.

**Add a model** is one section with four tabs, **Suggested**, **Hugging Face**, **Web address** and **Upload**; only the chosen one is drawn, and **＋ Add model** in the page heading jumps to it. **Suggested** lists the built-in models as compact rows, the ones suggested for your nodes first (the list opens on **Fits my nodes**: only models that fit at least one online node, and with no node online it shows everything; **All** shows the whole catalog, of which the best ten show until **Show all N models**; a search or a filter always shows every match),
with a search box and filters (**All**, **Fits my nodes**, **Fits in VRAM**, **Vision**). Each row shows the rating;
**Add and load…** adds the model (nodes download it) and loads it on the node you pick, and the **▾** next to it has
**Add · nodes download** and **Store on controller**. On a ready library model, **⋯ → Load on N nodes it fits** loads it
on every online node where it fits fully in VRAM (this replaces whatever those nodes had loaded, and asks first when it
would). **Load…** opens a node picker (rating per node, and which model it would replace).

## Loading a model on a node

### The Nodes page

The **Nodes** page (sidebar) shows a one-line summary on top (online, models loaded, jobs, total speed, free VRAM,
nodes that need attention), then one row per node, grouped into Needs attention, Healthy and Offline:
name with an update chip when a newer version is available, OS and version, the loaded model, CPU, RAM,
VRAM and disk bars, speed, a fix button for the first problem (failed load, model error, paused, no Vulkan,
low disk under 10 GB) and **Details**. Click a row (or **Details**) and a details panel opens on the
right with its load, speed and history graphs, the model controls, **Quick settings** (Model control, Allow commands,
Pause), what is changed from the defaults, storage use, **Restart**, **Logs**, **Run…**, **Remove**, and its recent jobs.
**All settings…** at the bottom opens every setting of that node in one searchable window (Model, Power and hours,
Commands, Storage, Engine, Identity). The list stays in view: click
another row to switch, use the arrows in the panel header to step through the nodes, and close it with the
cross, Esc, or a click on empty space. The panel floats over the page and the page underneath does not move; on a phone it fills the screen.
Beside **List** in the page heading, **Settings** shows the same settings as a table, one row per node: click a value to
change it, or select nodes and use **Set…** to change one setting on all of them. Bold values differ from the default.

**Many nodes.** From 8 nodes on, the page switches to a compact layout: a **filter bar** (search by name,
host, OS, GPU, loaded model or label; quick filters All, Online, Offline, Needs attention, Has GPU, No model
and Can update, each with a count; one chip per label; **Sort** by status, name or speed, remembered in this
browser) and one-line rows with a column header (offline rows keep **Wake** where it works). The update bar
above the list says how many nodes can update. **Recent jobs** shows the latest 8 with a node filter, a status filter and **Show more**. Housekeeping calls (chat titles, memory notes, summaries, benchmarks, update checks) are left out unless they failed; tick **Background** to see them. The **need attention** tile counts nodes with a warning and nodes that are offline (not ones asleep under Sleep when idle). The offer to install OpenSCAD shows only once someone in that browser has opened New 3D model.

### Pick best and Recommended

**Pick best** (on every row of the list and in the node's details, next to **Load model…** or **Change…**) opens a short
list of the three best coding models for that node, best first, each with how it fits, the expected
speed on CPU machines, the reason and how much would be downloaded. Choose one and press **Load this
model** (**Switch to this model** when one is loaded; that one is unloaded first), or **See all models…** for the full Load dialog. If
nothing fits, it says why. It uses the same ranking as **Recommended**.

**Pick best for all** (admins, in the Nodes header next to **Check cluster**) does the same for every node at
once. It first shows a proposal, one coding model per node with what it replaces and what would be
downloaded, and changes nothing until you press **Load these models**. Nodes are handled strongest first; when a
node's second or third pick is nearly as good (same fit, at least 60% the size) and no other node got it, the
node takes that one, so the cluster holds different models (useful for peer review) rather than copies of one.
Offline, paused, Manual, outside-hours and pooled nodes, and any node running a job or setting up a model, are
left alone and listed under "left alone"; the check is repeated when you confirm, so nothing running is
interrupted. Each change shows up in the Ready models log with **Undo**.
The node's details show **Recommended**: the best coding model that should still run fast on that
node (the biggest one, with the exceptions below), with the reason and a one-click **Load**. How it is chosen:
- A model that fits fully in GPU memory counts as fast.
- A model that fits in GPU memory goes before a split one that is up to a quarter bigger, and a 1-bit build
  counts for less than its size, because it answers worse than a 4-bit build of a smaller model.
- Models under 3B (Qwen3.5 2B, Qwen2.5-Coder 0.5B) are only picked where nothing bigger reaches half the target speed:
  they are too weak for project files.
- A model split between GPU memory and system RAM gets a speed estimate from the share that stays
  in VRAM. A mixture-of-experts model reads only a few percent of its weights per token, so a big
  one split this way can beat a smaller model that fits in VRAM; a dense model that would crawl
  cannot. This estimate is rough and has not been compared with real hardware.
- A CPU machine (including a Linux node with a GPU but no Vulkan driver, which runs the CPU build)
  is ranked by speed: the node times its own memory (about a second, at start-up) and the controller
  reads each model's GGUF header to see how many weights one token reads.
- An Apple Silicon Mac runs the model on its GPU from unified memory. Its estimate is the CPU one
  times 1.5, which is a guess until that Mac has a benchmark.
- **Speed floor.** A model expected to run slower than about 5 tok/s on that node (CPU, Apple Silicon
  or split) is not recommended while a faster one fits. If nothing reaches 5, the fastest model at
  3.5 tok/s or more is still recommended, with a note that it is under your target. Under 3.5 there is
  no pick; the models stay in the Load dialog with a slow warning. A target below 5 lowers both limits.
- **Target speed.** A slider beside *Context size* in the Load dialog (and one at the top of the Pick
  best dialog) sets the tok/s you want from this node, 2 to 32 or any number from 1 to 100. The
  default is 8. The pick is the best coding model estimated at or above the target; if none
  reaches it, the best at half the target or better, then the fastest. It is saved per node and
  applies to CPU machines, split GPU + RAM picks and Macs. A model that fits fully in VRAM has no speed
  estimate, so the target never rules it out. The estimates behind it (memory speed x 0.7 on CPU,
  x 0.85 more for mixture-of-experts, VRAM part 8x faster when split, x 1.5 on Apple Silicon) are
  on the careful side: six models timed on one CPU machine ran 10 to 75% faster. The GPU and Mac figures are guesses.
- The pick shows **~N tok/s** where there is an estimate; under half the target (4 tok/s by default)
  it is marked slow in orange. At or above the target (8 by default) counts as fast. A benchmark of a model on the node replaces the estimate for that
  model (and, on CPU machines and Macs, rescales the others).
- Sizes are checked against the memory that is free now: what other programs hold (a game, a
  browser) is left alone and the reason says so. The node's own loaded model does not count,
  because loading another one frees it. On CPU machines this is cautious only when the system
  reports the memory as used.
- A model that is not on the node yet is skipped when the disk is too small, or when it would pass
  the node's storage limit. If the limit is set to remove old models, their space counts as room
  and the reason says older models will be removed.
- Nothing is picked when no llama.cpp build exists for the node.

The estimates are conservative guesses until you compare them with real benchmarks; the full
**Load model** list still offers every model.

### The Load model dialog

**Load model…** on a node (**Change…** when a model is loaded) opens the full list. **Context size** is a slider (powers of two from 2K up to the
model's trained context, or 128K when that is not known) with a box beside it for an exact number. Under it,
the dialog shows the context cache that size needs and the total with the weights, and turns amber when that
is more than the GPU memory, more than the node can hold, or past the trained context. The controller reads
the model's GGUF header (layers, KV heads, head size, sliding window) when the model is added, from its own
copy or by streaming only the header from Hugging Face; until the header is read it falls back to the rough
estimate above. **Largest that fits** sets the biggest context whose estimate stays within the node's VRAM
(or RAM on a CPU node, or VRAM plus RAM when the weights alone do not fit the GPU), with 10% spare because the
estimate is not exact.

**Context cache** shrinks the context memory: 8-bit uses about half (answers are nearly identical), 4-bit about a
quarter (a small loss in quality), so a longer context fits; *8-bit float* (`f8_e4m3`) is the same size as 8-bit
and needs a newer llama.cpp that is not a Vulkan build (llama-server aborts with it on Vulkan; a node that cannot run it uses 8-bit instead and logs why); the estimate follows the choice. It needs flash
attention, which llama.cpp turns on by itself where it can (**Advanced → Flash attention** forces it on or off).

**Experts in system RAM** appears for mixture-of-experts models (the controller reads the expert sizes from the
model file). *Automatic*, the default, works out by itself how many layers to move
([how](cluster.md#automatic-settings-for-big-models-and-long-contexts)); *Off* moves none, *All experts* passes `--cpu-moe` to llama.cpp, and *First layers only* passes `--n-cpu-moe N`. The
attention weights and the context cache stay on the GPU, so a model larger than the VRAM can run much faster than
with a plain spill; the hint and **Largest that fits** count the experts against RAM instead of VRAM. If the extra
arguments already contain `--cpu-moe` or `--n-cpu-moe`, those win. Needs a llama.cpp build new enough to know the
flags; untested on real hardware.

**Calls at once** (2 to 4) lets a big node run that many model calls in parallel, for example writing one subtask
while reviewing another. Each call keeps the full context size, so the cache needs that many times the memory;
the estimate includes it, and the dispatcher gives the node that many calls. **Advanced → Draft model** loads a
small model of the same family (same tokenizer, under half the main model's size; a fifth or less works best)
for speculative decoding: it guesses a few tokens ahead and the main model checks them, often 1.5 to 2 times
faster for code on a GPU. A draft from a different family makes llama.cpp refuse to start, and the load fails
with its message. Outpost does not measure the gain by itself: compare the tok/s in the node's details with and
without it. The node's details list these options next to the speed. Outpost installs llama.cpp on the node (Vulkan for
GPUs, CUDA for NVIDIA cards on Windows, Metal on Macs, CPU otherwise), gets the model onto the node, and starts it. Downloads resume if
interrupted and are checked against Hugging Face's SHA-256. Progress shows in the node's details. The node
reloads the same model by itself after a reboot or update.

### How long a load may take

A model that has started loading gets 15 minutes plus 20 seconds for every GB of its files (40 seconds in a [memory pool](cluster.md#pooling-memory-experimental-off-by-default)), 6 hours at most. That is enough for a disk that reads 50 MB/s. On Linux nodes the error says when the server was still working at the end (a slow disk or network) or was stuck; elsewhere it names both causes. There a stuck server is given up sooner: after the first 15 minutes, 10 minutes without any work end the load. vLLM models have a fixed 15 minutes.

### Integrity re-check and node-to-node copies

**Integrity re-check:** after a node starts on a new Outpost version it hashes each stored model once in the
background and compares it with the SHA-256 recorded when the model arrived (a model about to load is checked
first). A mismatch means the file is corrupt on disk: the node deletes that model and reports it, and loading
it again fetches a fresh copy. A file that cannot be read at that moment (a disk or network folder that is away) is not a mismatch: the model stays, the load fails with the reason, and the next load checks again. A model whose files have the same size and modification time as at a check in
the last 7 days is not hashed again after an update, so a node that follows every build does not hold its
first load for minutes each time; `node.log` says when a load waits for a check. A model whose files changed in size or time since the
check is hashed before the next load, and so is one that did not start (at most once an hour). The same goes for
llama.cpp itself: when a model does not start and a file of the build is not as it was installed, the next load installs the build afresh.

**Node-to-node copies:** if another online node already holds the model, the new node copies it from up
to 3 such nodes over the LAN (TCP port 8444, 64 MiB chunks, resumable) instead of downloading again or
pulling it from the controller. The controller supplies the expected SHA-256, the peers' certificate
fingerprints and a one-time token; the node pins each peer's certificate, checks every chunk and then the
whole file, and only a match is stored. A peer that sends bad data is skipped for an hour. If no peer
works, it falls back to Hugging Face or the controller as before. A model stored on the controller is freed
there automatically once a node has been sent it and reports holding it (unless another node is still being sent
it; **Settings → Models → Model copies on the controller → Advanced** keeps the copy as well, and it is always kept while Local-only mode is on, because it could not be downloaded again); **Release to a node** (Models page) copies a stored model to the online node with
the most free disk and then frees the controller's copy, so that node becomes the seed. Release and **Free controller space** are held (greyed out, with the reason beside the status) while any node is copying that model or a release of it runs; a release that reaches its node waits for other nodes' copies to finish (up to 6 hours) before it deletes the controller's copy. `outpost install node` opens port 8444 in ufw, firewalld or (Windows, as
administrator) Windows Firewall when one is active. Nodes started by hand may need that port opened.
