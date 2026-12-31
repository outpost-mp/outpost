# Known limits

What Outpost does not do yet, and what has and has not been tried on real machines. Last brought up to date on 2026-12-24.

Part of the [Outpost user guide](USER-GUIDE.md).

See also [SECURITY.md](../SECURITY.md) for the security model and its limits (the Linux-only command sandbox, unsigned binaries and checksums).

## What has been tried on real machines

Most of Outpost is built and tested against stand-ins (a stub cloud model, a fake llama-server) and then checked on one small home cluster of Linux, Windows and Apple Silicon machines, some with a GPU. "Tried" below means it passed there at least once, not that it is proven on every machine or model. Anything not listed, including a feature marked **untested** on another page, should be assumed not tried.

- **Chat with local models** through a real llama-server, including the `/v1` API with a simple request: reading and editing Word, Excel, PDF and many other file types, pictures, transcribing an audio file, Run code, 3D models with OpenSCAD, skills, search of past chats, project chats and tasks, and web search with a local model. Local models do not get every request right.
- **Pooling** two Linux machines (a GPU node with a CPU-only node lending memory) over encrypted connections. More than one helper, and Windows or macOS helpers, have not been tried.
- **Updates and rollback** of the controller and of Linux nodes, and of an Apple Silicon Mac node. A nightly drill also upgrades and rolls back across published releases on the test rig.
- **Windows:** on Windows Server 2022 the node service, the Go tests, an update with rollback, a clean install and a restart of the machine have passed, and a second ordinary account could not get at Outpost's folder. A desktop Windows PC's tray, Defender behaviour, PowerShell test runs and Go install have not been checked.
- **macOS** (Apple Silicon only): the one-paste install, the system service, Metal on the GPU from that service, update and rollback, and the Go tests. The menu bar item, the Gatekeeper prompt, a restart left at the login window, and Intel Macs have not been checked.
- **Claude as the planner:** tasks have been run with the real API. The newest changes to its answer limits and spending caps have only been tried against a stand-in.
- **Hermes and OpenClaw** installed by Outpost: both installed, answered and wrote a file on the real cluster.
- **Failures:** unloading a model and hard-resetting a node during a chat. A node restart, a dropped network and a controller restart or crash during a chat have only been passed on the test rig.
- **Not tried on real hardware or services:** the OpenRouter API, the optional vLLM and Strata engines, picture and video generation, splitting a model across two GPUs, Wake-on-LAN and Sleep when idle.

## Limits and untested details

- Cluster size: no real cluster larger than 8 nodes has been tried. With simulated nodes on a 4-core machine that also
  ran the simulation (`sh testing/run_all.sh perf`), 1,000 nodes are comfortable: they are all back within 2 seconds
  after a cut, the Nodes page redraws in 70 ms and 400 API calls sent at once are answered in 3.6 seconds plus the time
  the models take. 5,000 nodes stay connected, but pages then wait 1 to 2 seconds. Updating hundreds of nodes at once
  makes the web UI slow (up to 8 seconds for an answer at 500) until the downloads are done. The state each open tab
  receives grows with the node count (about 25 KB a second compressed at 200 nodes, ten times that for a browser or
  proxy that does not take gzip).
- Models on one node: 5,000 and 20,000 stored models were fine for a simulated node; from about 25,000 its report is
  over the 4 MB limit and the controller refuses the node, with the reason in its log.
- Nodes in one pool: llama.cpp spreads a model over at most 16 graphics cards and processors, the main node's processor
  included, so at most 15 helpers with one graphics card (or none) each. Outpost refuses a bigger pool.
- Bad networks: measured on one machine with made-up links ([numbers](roadmap/bad-networks.md)). Nodes work with 3
  seconds of delay, 30% loss or 16 kbit/s, and lose nothing in cuts of up to 40 seconds; at 50% loss they drop out. A
  command that still runs when its node has been cut off for a minute is stopped.
- Years of data: with 8,000 chats, 5,000 tasks and 60 projects (1.1 GB, made up for a test on a 4-core machine) the
  controller starts in 2 to 4 seconds, uses about 1 GB of memory (it keeps every chat and task in memory), searches
  everything in a quarter of a second and makes a 316 MB backup in 9 seconds. With less than 1 GB for the controller it still
  works, down to about 640 MB, but backups take ten times as long.
- Big work (made-up data, simulated nodes and a stand-in model on a 4-core machine; `testing/e2e/worklimits.py`): a
  project of 100,000 files (272 MB) opens in a third of a second and its tests run on a node, but copying it there takes
  about 10 seconds each time and a task spends up to 7 seconds between steps listing the files. 1,000 tasks started at
  once were done in 4 minutes on four nodes, and 100 scheduled for the same minute all started within 2 seconds. A folder
  in Artifacts with 200,000 passages, the most it takes, is searched in 50 ms; the first search after the controller
  starts takes about 7 seconds. Reading 16 big Word files at once took 1.5 GB of memory. A node with an older Outpost
  gets the files of a big project one by one, which is slow: update it.
- Small machines: the sizes in [How small a machine can be](install.md#how-small-a-machine-can-be) were measured on a cloud
  machine held to that much memory, processor and disk speed. No Raspberry Pi or other board has been tried. The Arm version of
  the controller was started under emulation, which shows that it runs, not how fast.
- In a container ([Docker and Unraid](containers.md)): connectors that are programs do not run on the node, the sandbox
  needs one more Docker option for its full strength, and graphics cards, Unraid and Kubernetes are untested.
- One model per node at a time; each node runs one model call at a time unless it was loaded with
  **Calls at once** above 1. A node lending memory
  to a pool runs no model of its own.
- Nodes need a current Outpost version for agent mode: update old nodes before using it with them.
- Outpost installs Go, Chromium and OpenSCAD on Linux and Windows (64-bit Intel/AMD) nodes only, and Node.js and a C compiler on Linux nodes only; on a Mac or an Arm machine they are detected, not installed. The Chromium and OpenSCAD downloads come with no publisher checksum (see install.md). The installs and PowerShell test runs are untested on real Windows.
- MCP servers that are programs run on Linux nodes that can seal them off, never on the controller, Windows or macOS (see [Programs as connectors](chat-and-api.md#programs-as-connectors)). Three published servers were run this way, on one Debian 13 virtual machine; none on a real cluster.
- Screenshots need a Chromium or Chrome that can run headless on the node. A snap-packaged Chromium may not
  be able to read Outpost's work folder, and a screenshot over 1 MiB (a very tall page) is not collected.
- Sandboxed commands on Linux see only a few named devices in `/dev`. GPU tests need the node's GPU devices listed in
  `OUTPOST_SANDBOX_EXTRA_RW` (see [install.md](install.md)); this has not been tried on a real GPU node.
- On a Linux node the command sandbox also keeps commands away from the machine's local services (the account's D-Bus
  session, `docker.sock`, tmux), so a command cannot use them to start a program outside the sandbox. This needs user
  namespaces, or Linux 7.1 or newer. Where the system blocks user namespaces for ordinary programs (Ubuntu 23.10 and
  later do by default) on an older kernel, and the node runs as an ordinary user rather than root, commands can still reach those sockets: *sockets* is then missing from the
  list you see when hovering over the node's sandbox badge. Abstract sockets (names without a file, used by some X
  servers) are only closed on Linux 6.12 or newer, or when the command's network is off. Do not put such a node's account in the docker group if the
  machine runs other people's commands.
- A sandboxed command on Linux cannot set the setuid or setgid bit on a file or folder (`chmod u+s` and `chmod g+s`
  fail with "Operation not permitted", and so does copying a folder that has the bit with its modes kept). Where
  *readonly* is in the list you see when hovering over the node's sandbox badge, the folders a command may only read are
  read-only for it in every way. Where it is missing (no user namespaces, or `OUTPOST_SANDBOX_EXTRA_RO=/`), a command
  can still change the mode and the times of files that belong to the node's account in those folders; it cannot change
  what is in them. Run such a node as an account of its own, not as root.
  Sandboxed commands also get "not supported" from `io_uring` and `openat2`, as on an older kernel; programs fall back to the
  ordinary calls.
- On a kernel older than Linux 6.12 a sandboxed command can still stop other programs of the node's account; *signals*
  is then missing from the same list. Where *sockets* is missing, commands that run at the same time can see each
  other's shared memory (`/dev/shm`), and a file a command leaves there on purpose stays until the machine restarts.
- The low-level job history (Nodes page → Recent jobs) is kept in memory and clears on restart; tasks
  and their files are kept on disk.
- Service install: systemd on Linux, the Outpost Node service on Windows (admin shell) and a
  LaunchDaemon (root system service) on macOS, because macOS blocks login items from the local network.
  The macOS menu bar item has not been confirmed on a real Mac.
- A file over 1 MiB that a command produced is fetched by the controller through the node's file-sharing port
  (8444), which the controller must be able to reach. Task files over 1 MiB going to a node are downloaded by the node
  from the controller's own port. A failed build does not start fix rounds.
- Agent fix rounds cost more per round than the old single request, because the conversation is sent
  again on every step.
- **DeepSeek V4.1 Flash** (three Unsloth quants in the model catalog, marked *Special build*) is huge (233 to 395 GB to download) and, going by Unsloth's guide, needs a llama.cpp build with DeepSeek V4.1 support (the guide uses pull request #30817) and the extra Load arguments `--load-mode mmap --lazy-mode on`; whether the llama.cpp build Outpost downloads can load it is unconfirmed. Outpost sizes it by what stays in memory (122 to 234 GB), not by the whole download, with its usual margin, so a 128 GB machine will not show it as fitting. It is never suggested or placed automatically. Untested on any real machine.
- **Nemotron 3.5 Super VL** (120B-A12B, two quants in the catalog, marked *Special build*) comes from Unsloth, whose guide builds llama.cpp from its main branch without naming a pull request. Whether the llama.cpp build Outpost downloads knows the model is unconfirmed, and video input needs ffmpeg on the node. It is never suggested or placed automatically. Flint and Qwen3.8-Flash-Next are not in the catalog because the llama.cpp support they need had not been merged when checked (2026-12-02). The Qwen2.5-Coder 3B, 7B and 14B models are still in the catalog but no longer suggested; a 4 GB node is offered Qwen3.5 2B instead and a 2 GB node the 0.8B and 0.5B models. For a model marked *Special build*, Outpost installs the newest official llama.cpp release on the node before the load (other models use the [settled build](operations.md#updating)), so it loads as soon as an official release supports it; if a load of such a model fails, the message now names what it needs and the build the node runs.
- Vision projector (`mmproj`) file names and sizes in the model catalog are assumptions; check them
  the first time you download a Vision model. The Claude web search tool name and its price are
  unverified against the live API, and so are OpenRouter's web plugin (planner and chat
  search) and its per-result price.
- Chat web search with the local model (built-in DuckDuckGo scrape, Brave failover, `read_page`) has run
  with real local models on Linux; the Brave fallback and CAPTCHA handling are tested only against stubs, and
  Windows and macOS controllers are untested. DuckDuckGo's page layout is unofficial and may change.
- Idle unload is covered by unit tests but its reload timing is **untested with a real llama-server** on
  the cluster. A request that wakes an unloaded model waits for the whole load (large models take minutes),
  and a node restart reloads a model that was unloaded for idleness.
- Wake-on-LAN, working hours and schedules are tested with unit tests and the local test rig only; no
  machine was actually woken. "Only when the PC has been idle" is not built; working hours are clock times.
- Sleep when idle is tested with unit tests only: no machine has been suspended or woken by it yet. It is for
  Linux nodes; Windows and macOS nodes do not offer it.
- The `/v1` API has had only a simple request against a real llama-server; no real editor plugin or coding tool
  has been tried with it. Streamed tool calls arrive whole at the end, not piece by piece.

**Hermes in Outpost.** Needs a controller installed as a service on Linux with systemd. Tried with the real Hermes 1.1.1 on one Debian 13 virtual machine, and installed and used on the real cluster; other Linux versions and arm64 have not been tried. Hermes reaches web addresses only (http and https), not mail servers, SSH or anything on the home network. An update that changes a person's Hermes data cannot be undone by going back to the version before.

**OpenClaw in Outpost.** The same needs and limits as Hermes above. Tried with the real OpenClaw 2026.12.21 on one Debian 13 virtual machine. Its messaging apps, voice and plugins that need more than web addresses were not tried. It has no browser in there. Outpost's settings for it are written for this version: when its makers rename one, a new version fails its trial and the old one stays.

**Telegram and Discord.** Connecting and basic use work with the real apps; the rest was tried against stand-ins only. Only text is read from the phone, and settings, model loads, SSH and plans held for a click are done in Outpost.

**Home Assistant.** Tried with Home Assistant in Docker and its demo devices, not with Home Assistant OS, real devices or voice. It does not accept the certificate Outpost makes for itself: see [Integration recipes](integrations.md#home-assistant).

**The controller's own certificate authority.** Its certificate was accepted by Home Assistant; adding it to phones, browsers and operating systems has not been checked on real devices.

**Hermes and OpenClaw on a shared browser.** A tab of theirs that one person left open works as the next person's page once that person signed in to Outpost and opened the app. Close such tabs before somebody else signs in, or give each person a browser profile.

## Languages

The interface is in English; what people type, upload and search can be in any language ([what was tried](roadmap/every-language.md)). Known gaps:

- Searches compare words as they are written: endings and prefixes stay (Arabic *ال*, Russian or Hindi endings), so another form of a word is found only by meaning, with an embedding model for more than English such as Qwen3 Embedding.
- The size of a prompt is estimated at three bytes a token. Some models take more tokens for some languages (Hebrew, Bengali, Burmese, Amharic and emoji with Llama 3; Arabic, Korean and Hindi with models of 2023). A chat then notices that the model refused the prompt and sends a shorter one, and says so; tasks, research reports and the API do not try again.
- The encoding of a short text file that names none can be guessed wrong, above all Hungarian and Russian in capitals. Save it as UTF-8 if letters look wrong.
- A PDF whose Hebrew or Arabic has vowel signs can show them one letter off.
- Some PDFs, most often Chinese, Japanese or Korean ones, draw letters only by their number in the font and leave out every table that says which letter that is. Those letters read as �, and the chat warns when it is more than a tenth of the text. Ask for the original file, or attach a picture of the page.
- On a Windows node, a command that prints in the old console encoding instead of UTF-8 shows wrong letters. Python uses UTF-8 there, also for the files it opens (set `PYTHONUTF8=0` for the node to change that).

## Browsers

The web UI is tested in Chromium, Firefox and WebKit (Safari's engine) by the browser scripts in `testing/e2e/`, with Playwright's own builds on Linux. Real Safari on a Mac or iPhone and Firefox on Windows or macOS have not been tried. Headless Firefox on a machine without a GPU library has no WebGL, so the 3D model page then offers the STL download instead of drawing the model. Names, keyboard use, contrast and announcements are checked by a script (`a11y.py`) in all three engines; no real screen reader (VoiceOver, NVDA) has been tried.

## Linux arm64 on Ubuntu older than 24.04 runs CPU only

llama.cpp's Linux arm64 releases need glibc 2.38 (Ubuntu 24.04). A node on an older system (for example a Jetson on JetPack 6, Ubuntu 22.04, glibc 2.35) gets Outpost's own CPU-only compatible build instead (see install.md). There is no GPU/Vulkan build for it; use Ubuntu 24.04 or newer (JetPack 7) for that. The compatible build is made by a CI workflow after each llama.cpp release, so a brand new release can take up to a week to reach those nodes; the node keeps its current build meanwhile. Intel Macs without AVX2 likewise use a compatible build and run slower than newer Macs. These machines can pool memory only with each other, not with other nodes: every node in a pool must run the same llama.cpp build, and the compatible builds are made for version tags (`v1.2.0`) that have no files for anything else.

## Dictation and audio files

- The microphone needs a secure page: open Outpost by its `https://` address and accept its certificate first. Whether a browser lets a page with a self-signed certificate use the microphone differs by browser; Firefox on that setup has not been tried.
- Turning an audio file into text has run once on a real node; the microphone has only been tried on the test rig.
- Audio is cut into pieces of at most 30 seconds and turned into text piece by piece, so a word cut at a boundary may be missed, and a 60 minute file takes a while on a CPU. Silence is skipped.
- Which audio formats an audio file can be depends on the browser (MP3, WAV, OGG and FLAC are safe; M4A and AAC depend on the system on Firefox for Linux). Decoding a long file needs memory in the browser.
- Transcription quality of the small Qwen3-ASR 0.6B model has not been measured on this cluster; the 1.7B model may be better for noisy audio.
- Nodes older than this version are skipped for speech.

## Chat caches on nodes

- Linux nodes only: the unencrypted copy llama.cpp writes sits in an anonymous file in RAM (`memfd`) that only the node and llama.cpp hold open; Outpost has no equivalent on Windows and macOS yet and does not fall back to a disk.
- A node administrator can still read a chat while the model is answering it (it is in RAM and GPU memory unencrypted). Root, and programs running as the node's own account outside the command sandbox (commands on a node whose sandbox is off, or the basic sandbox on a Linux kernel older than 5.13), can reach the short-lived RAM copy through `/proc`. Keep the sandbox on for nodes that other people's commands run on. The kernel may move that copy to swap under memory pressure; use encrypted swap or no swap on a shared machine.
- A node that was offline when a chat was deleted keeps the (unreadable) file until it is 30 days old.
- A saved cache briefly needs as much free RAM as its size; with too little, it is not saved or loaded and the chat is read from the start.
- Saving and loading has been tried with a real llama-server on Linux. On a CPU-only node a returning 6,100 token chat answered in a few seconds instead of about 75 s after a reload. Large models, caches of several GB and the time saved on a GPU are untested.
