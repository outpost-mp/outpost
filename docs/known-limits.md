# Known limits

What Outpost does not do yet, and what is untested.

Part of the [Outpost user guide](USER-GUIDE.md).

See also [SECURITY.md](../SECURITY.md) for the security model and its limits (the Linux-only command sandbox, unsigned binaries and checksums).

- Cluster size: the controller has been measured with up to 200 simulated nodes (`sh testing/run_all.sh perf`; at 200,
  state answers take about 5 ms and every node reconnecting at once takes about 20 ms), but no real cluster larger than about
  10 nodes has been tried. The state each open tab receives grows with the node count (about 25 KB a second compressed at
  200 nodes, ten times that for a browser or proxy that does not take gzip).
- One model per node at a time; each node runs one model call at a time unless it was loaded with
  **Calls at once** above 1. A node lending memory
  to a pool runs no model of its own.
- Nodes need this Outpost version for agent mode: update nodes before using it with them.
- Outpost installs Go, Chromium and OpenSCAD on Linux and Windows (64-bit Intel/AMD) nodes only; on a Mac or an Arm machine they are detected, not installed. The Chromium and OpenSCAD downloads come with no publisher checksum (see install.md). The installs and PowerShell test runs are untested on real Windows.
- Screenshots need a Chromium or Chrome that can run headless on the node. A snap-packaged Chromium may not
  be able to read Outpost's work folder, and a screenshot over 1 MiB (a very tall page) is not collected.
- Sandboxed commands on Linux see only a few named devices in `/dev`. GPU tests need the node's GPU devices listed in
  `OUTPOST_SANDBOX_EXTRA_RW` (see [install.md](install.md)); this has not been tried on a real GPU node.
- The low-level job history (Home → Recent jobs) is kept in memory and clears on restart; tasks
  and their files are kept on disk.
- Service install: systemd on Linux, the Outpost Node service on Windows (admin shell) and a
  LaunchDaemon (root system service) on macOS, because macOS blocks login items from the local network.
  The macOS menu bar item is built but has never run on a real Mac; whether Metal works from the system
  service is untested.
- Files over 1 MiB travel between the controller and exec nodes through the node's file-sharing port
  (8444), which the controller must be able to reach. A failed build does not start fix rounds.
- Agent fix rounds cost more per round than the old single request, because the conversation is sent
  again on every step.
- **DeepSeek V4.1 Flash** (three Unsloth quants in the model catalog, marked *Special build*) is huge (233 to 395 GB to download) and, going by Unsloth's guide, needs a llama.cpp build with DeepSeek V4.1 support (the guide uses pull request #30817) and the extra Load arguments `--load-mode mmap --lazy-mode on`; whether the llama.cpp build Outpost downloads can load it is unconfirmed. Outpost sizes it by what stays in memory (122 to 234 GB), not by the whole download, with its usual margin, so a 128 GB machine will not show it as fitting. It is never suggested or placed automatically. Untested on any real machine.
- **Nemotron 3.5 Super VL** (120B-A12B, two quants in the catalog, marked *Special build*) comes from Unsloth, whose guide builds llama.cpp from its main branch without naming a pull request. Whether the llama.cpp build Outpost downloads knows the model is unconfirmed, and video input needs ffmpeg on the node. It is never suggested or placed automatically. Flint and Qwen3.8-Flash-Next are not in the catalog because the llama.cpp support they need had not been merged when checked (2026-12-02). The Qwen2.5-Coder 3B, 7B and 14B models are still in the catalog but no longer suggested; a 4 GB node is offered Qwen3.5 2B instead and a 2 GB node the 0.8B and 0.5B models. Outpost already installs the newest official llama.cpp release on a node before every load (up to an hour old release list), so a model marked *Special build* loads as soon as an official release supports it; if a load of such a model fails, the message now names what it needs and the build the node runs.
- Vision projector (`mmproj`) file names and sizes in the model catalog are assumptions; check them
  the first time you download a Vision model. The Claude web search tool name and its price are
  unverified against the live API, and so are OpenRouter's web plugin (planner and chat
  search) and its per-result price.
- Chat web search with the local model (built-in DuckDuckGo scrape, Brave failover, `read_page`) is tested
  only against stubs: live DuckDuckGo and Brave behaviour, real models calling the tools, the cluster, Windows
  and macOS are untested. DuckDuckGo's page layout is unofficial and may change; CAPTCHA pages are detected
  and answered with the Brave fallback when a key is saved.
- Idle unload is covered by unit tests but its reload timing is **untested with a real llama-server** on
  the cluster. A request that wakes an unloaded model waits for the whole load (large models take minutes),
  and a node restart reloads a model that was unloaded for idleness.
- Wake-on-LAN, working hours and schedules are tested with unit tests and the local test rig only; no
  machine was actually woken. "Only when the PC has been idle" is not built; working hours are clock times.
- Sleep when idle is tested with unit tests only: no machine has been suspended or woken by it yet. It is for
  Linux nodes; Windows and macOS nodes do not offer it.
- Chat and the `/v1` API are tested against a fake node only, never with a real llama-server, a real
  editor plugin or a thinking model. Streamed tool calls arrive whole at the end, not piece by piece.
- Everything built since 0.8.0 is **untested on the real cluster** (nodes, GPUs, real transfer speeds), on real Windows
  (service, PowerShell test runs, Go install, Defender) and on a real Mac. It was tested against stub
  Claude and OpenRouter servers and fake llama-server and Chromium. The live OpenRouter API was never
  called.


## Browsers

The web UI is tested in Chromium, Firefox and WebKit (Safari's engine) by the browser scripts in `testing/e2e/`, with Playwright's own builds on Linux. Real Safari on a Mac or iPhone and Firefox on Windows or macOS have not been tried. Headless Firefox on a machine without a GPU library has no WebGL, so the 3D model page then offers the STL download instead of drawing the model.

## Linux arm64 on Ubuntu older than 24.04 runs CPU only

llama.cpp's Linux arm64 releases need glibc 2.38 (Ubuntu 24.04). A node on an older system (for example a Jetson on JetPack 6, Ubuntu 22.04, glibc 2.35) gets Outpost's own CPU-only compatible build instead (see install.md). There is no GPU/Vulkan build for it; use Ubuntu 24.04 or newer (JetPack 7) for that. The compatible build is made by a CI workflow after each llama.cpp release, so a brand new release can take up to a week to reach those nodes; the node keeps its current build meanwhile. Intel Macs without AVX2 likewise use a compatible build and run slower than newer Macs.

## Dictation and audio files

- The microphone needs a secure page: open Outpost by its `https://` address and accept its certificate first. Whether a browser lets a page with a self-signed certificate use the microphone differs by browser; Firefox on that setup has not been tried.
- Audio is cut into pieces of at most 30 seconds and turned into text piece by piece, so a word cut at a boundary may be missed, and a 60 minute file takes a while on a CPU. Silence is skipped.
- Which audio formats an audio file can be depends on the browser (MP3, WAV, OGG and FLAC are safe; M4A and AAC depend on the system on Firefox for Linux). Decoding a long file needs memory in the browser.
- Transcription quality of the small Qwen3-ASR 0.6B model has not been measured on this cluster; the 1.7B model may be better for noisy audio.
- Nodes older than this version are skipped for speech.

## Chat caches on nodes

- Linux nodes only: the unencrypted copy llama.cpp writes sits in an anonymous file in RAM (`memfd`) that only the node and llama.cpp hold open; Outpost has no equivalent on Windows and macOS yet and does not fall back to a disk.
- A node administrator can still read a chat while the model is answering it (it is in RAM and GPU memory unencrypted). Root, and programs running as the node's own account outside the command sandbox (commands on a node whose sandbox is off, or the basic sandbox on a Linux kernel older than 5.13), can reach the short-lived RAM copy through `/proc`. Keep the sandbox on for nodes that other people's commands run on. The kernel may move that copy to swap under memory pressure; use encrypted swap or no swap on a shared machine.
- A node that was offline when a chat was deleted keeps the (unreadable) file until it is 30 days old.
- A saved cache briefly needs as much free RAM as its size; with too little, it is not saved or loaded and the chat is read from the start.
- Never run with a real model in the build environment: the save and load calls, the sizes and the time saved are untested on real nodes.
