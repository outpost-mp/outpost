<img src="web/icons/icon.svg" alt="" width="72" align="right">

# Outpost

**Turn the computers on your home network into one local AI cluster.**

Outpost is a self-hosted system for fanning programming tasks out across your own machines. You
describe a task in a web page. A planner (Claude, OpenRouter, or a local model on one of your
machines) splits it into small subtasks. You approve the plan, your machines write the pieces in
parallel with local models (llama.cpp), and Outpost reviews the result, runs the tests, fixes
failures and hands you a zip.

It is also a place to chat with those models (with documents, pictures, code running, web search and connectors to other
services), to make images, short videos and 3D models, and to point other tools at your cluster through OpenAI-compatible,
Anthropic, Ollama and MCP endpoints. You can reach it from your phone through Telegram or Discord.

It is a single self-contained binary with two modes, and you install no other software by hand:

- **Controller**: the web UI, planning, job dispatch, and storage for models and releases. One per cluster.
- **Node**: runs llama.cpp and commands for the controller. Keeps no job data after a job, apart from chat caches that are encrypted with keys only the controller holds (you can turn them off). As many as you like.

![A chat answer with headings, lists, a table and a link, and the message box docked at the bottom](docs/images/chat-dark.png)

*Chat: ask anything, attach documents or screenshots, and the best free node answers. Formatted answers, live previews, versions and branching.*

![Chat in Task mode: the chat box with its task options, and sample tasks to start from](docs/images/task-mode-dark.png)

*Task mode in Chat: describe what you want, or start from a sample task. The planner asks questions if anything is unclear.*

![A plan card after the planner's questions: three subtasks, time estimates and an "Approve and start" button](docs/images/plan-dark.png)

*Nothing runs until you approve the plan. You can edit it, change a subtask's priority, or ask for changes below.*

![A task mid-run: a progress bar, one finished subtask and one being written](docs/images/task-working-dark.png)

*A task in progress, with live model output for each subtask. Outpost also follows your system's dark mode.*

![The Nodes page: cluster summary tiles, an update bar, then one row per node grouped into Healthy and Offline, with load bars and speed](docs/images/nodes-dark.png)

*Nodes: what each machine is doing, its loaded model and speed. One row per node, details in a side panel, and bulk actions for the ones you tick.*

![The Models page: Ready models per role (coding, general, vision, embeddings, images) above the model library](docs/images/models-dark.png)

*Models: Outpost keeps a model ready for each role on the best nodes by itself. Below, the library and a Discover list download from Hugging Face, with a fit estimate for each of your nodes.*

![A project page with the project conversation in the middle and the Threads panel on the right](docs/images/project-dark.png)

*A project: talk to the project in the middle; work that needs its own conversation becomes a thread, listed with the project's artifacts in the panel on the right.*

![Settings, Tasks section: default planner and the order of the Auto (local + API) planner](docs/images/settings-dark.png)

*Settings: your own defaults first, then the cluster sections for admins, with a search box at the top.*

These screenshots were taken from the [local test rig](testing/README.md) with a stub Claude API, a fake
model and demo data, so the output text is canned, not real model output.

## Quick start

1. **Install the controller** on one always-on Linux machine ([commands below](#install)).
2. **Open its web UI** (`https://<controller>:8443`), accept the self-signed certificate warning and choose an admin password. A short setup wizard follows (name, where models live, first node, a starter model, privacy and updates); every step can be skipped and changed later in Settings.
3. **Add each other machine as a node**: paste the single command the wizard shows, or later click **Add node** on the **Nodes** page.
4. **Load a model** on a node (the wizard and **Pick best** suggest ones that fit each machine) and chat with it.
5. **Describe a task**, answer any questions, approve the plan, and download the result.

The [Getting started guide](docs/getting-started.md) walks through each step with what you should see, and
[Troubleshooting](docs/troubleshooting.md) covers what to do when a step does not work.

## Key features

### Tasks and projects

- **Parallel tasks.** A plan is split into subtasks that run on different nodes at once, with peer review, test runs on an exec-enabled node and automatic fix rounds. **Agent mode** investigates and fixes existing code.
- **Projects.** Each keeps its files, git settings and instructions, and has a project chat that answers quick questions, gives each piece of work a thread of its own and tells you what came of it. Link a [git repository](docs/own-repository.md) for a branch and pull request per task.
- **Your choice of planner.** Claude, OpenRouter, a local model on a node, or an *Auto* order that tries your own nodes first and falls back to the cloud only if you allow it.
- **Hands-off runs.** Saved, scheduled and event-started tasks, working hours, Wake-on-LAN, notifications, spending caps for cloud planners, and tasks that resume after a controller restart.

### Chat

- **Everyday chat.** Edit, regenerate, branch and search; attach screenshots, audio or documents (PDF, Office, OpenDocument, Apple, email, archives and more); dictate; run code; search the web; or use **Research (across nodes)** for a cited report.
- **It remembers, if you want.** Optional memory across chats and projects, look-up of earlier chats, and **Artifacts**: your own folders of files that chats can search.
- **Connectors and tools.** MCP servers (on the web, or a program Outpost runs sealed off on a node), and for admins, commands over SSH and calls to Gitea, Forgejo, GitHub or Proxmox. Anything that changes something on a server asks first.
- **Skills.** Folders of instructions, laid out like Claude's skills, that a chat loads when they fit. Some are built in, and you can write, upload or share your own.
- **Making things.** [3D models](docs/3d-models.md) through OpenSCAD with an STL download, and [images and short videos](docs/images-generation.md).

### Nodes and models

- **Model management.** Download from Hugging Face or a web address, upload, or use a model folder on a NAS. **Pick best** and fit estimates choose for each machine, and disk clean-up is automatic.
- **Smart routing.** The strongest loaded model gets the hardest work; benchmarks, best-of-N on spare nodes, and optional memory pooling across machines (experimental, off by default).
- **Other engines.** vLLM can run alongside llama.cpp, and a model server you run yourself can be attached to a node.

### With your other tools

- **APIs.** An OpenAI-compatible `/v1` API, Anthropic Messages and Ollama APIs, and Outpost as an MCP server for Claude Code and Claude Desktop.
- **Command line.** The same binary is a client (`outpost status`, `outpost task run "..." --wait`, `outpost ask`), and `outpost launch` starts Claude Code, Codex, opencode, Hermes Agent or OpenClaw connected to your cluster.
- **Assistants and home automation.** The controller can install [Hermes Agent](docs/integrations.md#hermes-in-outpost) and [OpenClaw](docs/integrations.md#openclaw-in-outpost) for you, one sealed copy per account, and [Home Assistant](docs/integrations.md#home-assistant) can use your models or be controlled from a chat.
- **On your phone.** [Telegram](docs/operations.md#telegram) or [Discord](docs/operations.md#discord): get alerts, approve plans, answer the planner's questions and chat.

### Running it

- **Accounts.** Admins and plain users, invite links, per-person chats, shareable projects, API tokens and an audit log.
- **Safety.** Sign-in lockout, encrypted backups, a Linux command sandbox, model programs kept from phoning home, and a Local-only mode that keeps the whole cluster off the internet. See [SECURITY.md](SECURITY.md).
- **Certificates and remote access.** Outpost can make a [certificate that other apps trust](docs/operations.md#a-certificate-other-apps-trust), and can be reached from away over [Tailscale or WireGuard](docs/remote-access.md).
- **Updates.** From the web UI, with rollback.

## Install

Download the binary for each machine's platform from the [releases page](https://github.com/outpost-mp/outpost/releases):
`outpost-linux-amd64`, `outpost-linux-arm64`, `outpost-darwin-amd64`, `outpost-darwin-arm64`
or `outpost-windows-amd64.exe`. The install command checks the download against the release checksums, which are signed (the controller checks the signature when it updates); the programs themselves are not code-signed (see [docs/BUILDING.md](docs/BUILDING.md) to verify downloads or build from source).

### Controller (Linux, systemd)

One paste that downloads the latest release for this machine (amd64 or arm64), checks it against the published `SHA256SUMS` and installs the controller (needs `curl`, `sudo` and systemd):

```bash
A=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/'); B=https://github.com/outpost-mp/outpost/releases/latest/download; cd ~ && curl -fsSLO $B/outpost-linux-$A && curl -fsSL $B/SHA256SUMS | grep " outpost-linux-$A\$" | sha256sum -c - && sudo chmod +x ~/outpost-linux-$A && sudo ~/outpost-linux-$A install controller
```

Or, with the binary already on the machine (downloaded by hand or copied over):

```bash
sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install controller
```

The controller's address is detected automatically; add `--advertise https://HOST:8443` only if nodes must reach it by another name or address. If the machine runs a firewall (for example `sudo ufw allow 8443/tcp`), open the web UI port 8443 on it yourself: the install opens only the nodes' file-sharing port 8444, and only on nodes. The first install sets
no password: open the web UI straight away and choose one on the "Set up Outpost" screen; the setup wizard then walks through the rest. Whoever
opens it first sets the password, and by default only LAN addresses are accepted for this step.

### Nodes

On the **Nodes** page click **Add node**, then paste the command it gives you on the node. The top boxes are a one-line `curl ... | sh` (Linux/macOS) and a PowerShell one-liner (Windows) that download the binary from the controller and install it. Or copy the binary yourself; the commands then look like this:

| Platform | Command |
| --- | --- |
| Linux | `sudo chmod +x ~/outpost-linux-amd64 && sudo ~/outpost-linux-amd64 install node --join <token>` |
| Windows (Administrator PowerShell) | `.\outpost-windows-amd64.exe install node --join <token>` |
| macOS | `chmod +x ./outpost-darwin-arm64 && sudo ./outpost-darwin-arm64 install node --join <token>` |

- **Linux** installs a systemd service that starts at boot. GPU nodes use llama.cpp's Vulkan build and need the system Vulkan driver (`sudo apt install libvulkan1 mesa-vulkan-drivers`).
- **Windows** installs the **Outpost Node** service and adds a Microsoft Defender exclusion for `C:\ProgramData\outpost`.
- **macOS** installs a system service (LaunchDaemon) that starts at boot, plus a menu bar item; macOS blocks login items from the local network.

**Docker, Compose or Unraid:** there is also a container image for the controller and for nodes (nodes in a container are beta); see [Outpost in Docker](docs/containers.md).

Everything else (llama.cpp builds, models, the Go toolchain for test runs) is fetched by the
controller and copied to nodes. Step by step: [Getting started](docs/getting-started.md). Every option, the tray icon and Windows and macOS
details: [Installing and first run](docs/install.md#install-starts-at-boot). Something not working:
[Troubleshooting](docs/troubleshooting.md).

## How updates and dependencies work

Outpost ships as one binary, and it is built so that most things you depend on can change **without a new Outpost release**. Only the pieces that must be in the binary are inside it.

| Piece | Where it lives | How it gets updated |
| --- | --- | --- |
| **Outpost itself** (controller, node, web UI) | One binary per platform. The web UI, the licence, Mermaid for diagrams and the Go libraries (vendored) are inside it. On Linux x64 it also carries `libgomp`, which llama.cpp needs, and on Linux `libatomic`, which Node.js needs; minimal installs lack both. | The update bar on the **Nodes** page. The controller checks this project's GitHub releases (or a repository you choose), verifies each download against `SHA256SUMS`, and updates idle nodes first, then itself. Every machine keeps the previous version, and a bad update rolls back by itself. |
| **llama.cpp** (runs the models) | **Not in the binary.** The controller downloads the official llama.cpp release for each node's platform and GPU, once, and serves it to the nodes. | Automatically, with no Outpost update. Nodes keep one settled llama.cpp build and move it about once a week: one node tries the newest release first and the rest follow after it has loaded a model and passed a check (**Update llama.cpp** in the Updates details moves sooner). A node keeps the build it uses plus the previous one. If a newer build cannot be installed or does not run on that machine, the build that already worked stays, and a model that will not load on a freshly installed build sends the node back to its previous one. **Settings → Updates → Advanced → llama.cpp builds** can hold nodes to one build or take builds from another GitHub repository; the default is the settled build. |
| **Suggested models** | `catalog.json`, published with each Outpost release. | The controller fetches the newest list on top of the one built in: entries are updated and added, none removed, so new models appear on the Models page without updating Outpost. |
| **Models** | Downloaded from Hugging Face onto the node (or copied from another node). | When you pick a model. Nothing is bundled. |
| **Hermes Agent and OpenClaw** (optional) | Not in the binary. The controller downloads the makers' own releases when an admin chooses **Install**. | At night, tried first and rolled back if it does not start. |
| **Toolchains** (Go, OpenSCAD) | Downloaded by the controller, checked against their published SHA-256, pushed to the nodes that run commands. | When you install them from the Nodes page. |

The practical result: a new llama.cpp release (support for a new model family, a speed-up) reaches your nodes the next time they load a model, while an Outpost release is only needed for changes to Outpost. Nodes keep no job data (only models, programs and encrypted chat caches), so none of this touches your work. The details, including pointing the update check at another repository, automatic install and rollback, are in [updates, security and operations](docs/operations.md).

## What it has been tested with

Measured on a 4-core cloud machine with 16 GB of memory, with made-up data and simulated nodes. These are tests of Outpost itself, not of how fast models answer: that depends on your hardware ([how to measure it](docs/BENCHMARK.md)).

| Tested with | Result |
| --- | --- |
| **About five years of heavy use**: 8,000 chats, 5,000 tasks and 60 projects (1.1 GB) | The controller starts in 2 to 4 s and uses about 1 GB of memory. Searching everything takes about 0.2 s, the web page shows its sidebar in about 0.3 s, and a backup takes about 9 s. |
| **Very long chats**: 4,000 messages in one chat | Opens in about 0.1 s and saves in about 30 ms. |
| **1,000 nodes** connected at once | All are back within 2 s after the network is cut, and the Nodes page redraws in 70 ms. 5,000 nodes stay connected, but pages then take 1 to 2 s. |
| **20 people at once** on 3 nodes, each with two browsers and an API token | Nobody was shown anyone else's data, and everyday requests such as the chat list were answered in under 5 ms. When the nodes are busy, people take turns. |
| **1,000 tasks** started at once on 4 nodes | All done in 4 minutes with a stand-in model. 100 tasks scheduled for the same minute all start within 2 s. |
| **Text in ten kinds of writing** (Arabic, Hebrew, Chinese, Japanese, Korean, Thai, Hindi, Russian, accented letters, emoji) in names, files, chats and searches | Names, searches, downloads and page layouts work in all of them, on a desktop and a phone. The interface itself is in English. |
| **A project of 100,000 files** (272 MB) | Opens in about 0.3 s, and its tests run on a node. |
| **More than 1,000 [crashes and simulated power cuts](docs/roadmap/crash-drill.md)** at random moments during chats, tasks, uploads and updates | Of about 196,000 changes that Outpost had confirmed, none was lost or damaged. |
| **[Bad networks](docs/roadmap/bad-networks.md)** between a node and the controller | Works, slowly, with up to 3 s of delay there and back, 30% packet loss, or a line of only 16 kbit/s; at 50% loss nodes drop out. A cut of 40 s loses nothing, and after a cut of up to 5 minutes a node is back within 16 s. Sharing one model between machines needs a fast, clean local network. |
| **Little memory**: a machine held to less and less RAM | The controller itself runs in 32 MB when empty, 128 MB with a year of work, and 1 GB with five years. A node needs about 10 MB plus its model ([how small a machine can be](docs/install.md#how-small-a-machine-can-be)). |

It has also been run through [full disks](docs/roadmap/full-disks.md), [internet outages](docs/roadmap/internet-outage.md), [wrong clocks](docs/roadmap/wrong-clocks.md), a [simulated year without a restart](docs/roadmap/long-uptime.md) and [nodes and controllers lost mid-answer](docs/roadmap/failure-drills.md), and every night older releases are [upgraded and rolled back](docs/roadmap/upgrade-drill.md).

The largest real cluster so far has 8 nodes, and no real small board, such as a Raspberry Pi, has been tried. The crash test ran on Linux only. The tests are in the repository (see [testing](testing/README.md)), and [known limits](docs/known-limits.md) has the details.

## Platform status

Outpost is developed and tested on Linux, mostly on a small home cluster plus a local test rig with a stub Claude API and a fake model server. It is written with Claude Code and has had only the maintainers' own security reviews (see [SECURITY.md](SECURITY.md)). **Treat everything else as untested until you have tried it:**

- **Windows:** the node service and the Go tests pass on Windows Server 2022. A desktop Windows PC (tray icon, Defender,
  self-update, PowerShell test runs, GPU use from a service) has not been checked. Commands on Windows and macOS nodes
  are not confined, so plain users' commands stay off those nodes unless an admin allows them.
- **macOS:** install, the system service, Metal, update and rollback have been tried on Apple Silicon. The menu bar item,
  the Gatekeeper prompt and Intel Macs have not.
- Hermes and OpenClaw installed by Outpost, and Telegram and Discord, are new. Telegram and Discord have only been tried against stand-ins, and the assistants' pages say what was and was not tried.
- Real people sharing one controller (accounts, projects shared between them) is tested only in the rig.
- The newest features (the MCP, Anthropic and Ollama endpoints, 3D models, research mode, memory pooling over TLS, the cluster tools in chat) have mostly been exercised only in the test rig and in unit tests; the live OpenRouter API was never called.

Take an encrypted backup (Settings) before you put real work in it, and keep it somewhere other than the controller. The full list of known limits is in the [user guide](docs/known-limits.md).

## Documentation

| Read this | For |
| --- | --- |
| [Getting started](docs/getting-started.md) | From nothing to a working cluster, step by step; [troubleshooting](docs/troubleshooting.md) when a step fails |
| [Integration recipes](docs/integrations.md) | Hermes, OpenClaw, Home Assistant, Open WebUI, LiteLLM, n8n and MCP servers |
| [User guide](docs/USER-GUIDE.md) | Everything else, by topic: [install and first run](docs/install.md), [models](docs/models.md), [tasks](docs/using-tasks.md), [your own repository](docs/own-repository.md), [nodes working together](docs/cluster.md), [chat and API](docs/chat-and-api.md), [updates, security and operations](docs/operations.md), [known limits](docs/known-limits.md) |
| [SECURITY.md](SECURITY.md) | Threat model, protections, limits, reporting a problem |
| [docs/BUILDING.md](docs/BUILDING.md) | Verifying downloads, building from source |
| [docs/BENCHMARK.md](docs/BENCHMARK.md) | Measuring node speed over time, to spot a slower release |
| [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) | Data folders, node connection, task lifecycle, update flow |
| [docs/ROADMAP.md](docs/ROADMAP.md) | Roadmap and feature list: what was built, what is proposed or dropped, what is untested |
| [CONTRIBUTING.md](CONTRIBUTING.md) | Changing the code: set-up, code map, rules, concurrency pitfalls, the doc checks |
| [testing/README.md](testing/README.md) | The local test rig |

## License

Outpost is free software under the GNU Affero General Public License v3.0 only (`AGPL-3.0-only`);
see [LICENSE](LICENSE). Copyright (C) 2026 outpost-mp. The web UI links to the source of the
running version and to `/licenses`. Third-party licences, including the `libgomp` and `libatomic` libraries bundled
in Linux builds, are in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt) and in the
[user guide](docs/USER-GUIDE.md#third-party-code-inside-the-binary). This is not legal advice.
