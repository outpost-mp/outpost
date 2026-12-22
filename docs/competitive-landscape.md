# How Outpost compares with other self-hosted AI tools

A research snapshot taken on **2026-12-22**. These tools change weekly, so check a claim again before acting on it.

**Method and limits.** The Outpost column comes from this repository's docs and code. The other columns come from public
pages (listed under [Sources](#sources)), mostly changelogs, docs pages and release summaries, some of them third-party.
None of the other tools was installed or run. "Not found" means the pages read did not mention it, not that it
does not exist. "Not checked" means it was not looked into.

## The short version

- Outpost's niche (one binary, a controller and many nodes, a web UI, and tasks that are planned, approved, built in
  parallel and tested) is not what the desktop apps do. LM Studio, Jan and GPT4All serve one person on one machine
  (LM Studio can also reach your other machines). Ollama is mainly a model server. LocalAI is the closest
  competitor: it has a distributed mode, agents, users and a very wide feature list.
- The gaps most worth closing are small ones in the API (loading and listing models by name) and one in scheduling
  (a second copy of a busy model). Most other missing features are not worth copying.
- The other large difference is maturity, not features: Outpost's Windows and macOS support is only partly tried (see
  [known limits](known-limits.md)).

## Comparison

| | **Outpost** | **Ollama** | **LM Studio** (and its Bionic app) | **Jan** | **LocalAI** | **GPT4All** |
| --- | --- | --- | --- | --- | --- | --- |
| Shape | Controller and node from one binary, web UI | CLI, server and desktop app | Desktop app plus a headless daemon (llmster) | Desktop app and CLI agent | Server with web UI | Desktop app |
| Several machines | Yes, central to the design | Not built in (community forks add it) | LM Link: use models on your other devices; you pick the device | Not found | Distributed mode (needs PostgreSQL), peer-to-peer options | Not found |
| One model split across machines | Experimental llama.cpp pooling | Not built in | Not found | Not found | Peer-to-peer sharding for llama.cpp models | Not found |
| Engines | llama.cpp; optional vLLM; attach your own server | llama.cpp based, plus MLX on Apple | llama.cpp and MLX | llama.cpp | Many backends | Not checked |
| APIs | OpenAI (chat, Responses, embeddings, images), Anthropic, Ollama, MCP server | Its own, OpenAI, coding-agent launchers | Its own (stateful), OpenAI, coding-agent integrations | OpenAI-style local server | OpenAI-style and more, including realtime voice | Local API server |
| Load a model when an API asks for it | OpenAI chat and Responses only | Yes | Yes | Not checked | Yes | Not checked |
| MCP tools in chat | Remote HTTP servers only | Not checked | Local and remote | Local (stdio) and remote | Local (stdio) and remote | Not checked |
| Web search, documents | Yes, many file types | Web search; documents not checked | Documents, connectors (Gmail, Drive, Calendar) | Web search, attachments | Web search, searchable collections | Local documents (LocalDocs) |
| Agents and multi-step work | Planned tasks with approval, parallel nodes, review, tests, agent mode | Launches outside coding agents | Agent app with terminal and skills | Agent with subagents | Saved agents, triggers, inbox | Not found |
| Users and permissions | Admins and users, invite links, audit log | No sign-in on the local server | API permission keys | Not found | Roles, OAuth, per-user keys | Not found |
| Images, video, speech | Images, video (untested), 3D, dictation | Text-to-speech; images not checked | Read aloud | Not checked | Images, video, 3D, speech both ways, live voice | Not found |
| Updates | Whole cluster from the UI, with rollback | Per machine | Per machine | Per machine | Not checked | No release since v3.10.0 |

**GPT4All** looks dormant. Its latest release is still v3.10.0 (February 2025), and a user's
[open issue](https://github.com/nomic-ai/gpt4all/issues/3708) says it is no longer maintained, with no maintainer
reply when checked. It is not worth tracking.

**Nearby tools.** [exo](https://github.com/exo-explore/exo) splits one model across machines, mainly Apple Silicon Macs
(its Linux build has no GPU support yet). [GPUStack](https://docs.gpustack.ai/latest/overview/) manages GPU clusters
for datacentre engines such as vLLM and SGLang. [Open WebUI](https://changelogs.us/open-webui/updates/v0.14.0/) is a
team chat front end that can already sit on top of Outpost ([recipe](integrations.md)).

## Gaps worth closing, ranked

Effort is a rough guess: **S** is about one thread's work, **M** a few, **L** a design first.

### 1. Load and list models by name on every API (S)

`/v1/chat/completions` and `/v1/responses` load a library model on an idle node when a request names it. The
Anthropic (`/v1/messages`) and Ollama (`/ollama/api/chat`, `/ollama/api/generate`) routes do not: they answer 404
unless a node already has it. `GET /v1/models` and `/ollama/api/tags` also list only loaded models, so a tool's model
picker cannot offer the rest of the library.

**Why it matters:** clients written for Ollama expect to name any model they have and get an answer. On a cluster,
people also should not need to open the web UI to change models.

### 2. Start a second copy of a busy model (M)

When every node holding a model is busy, an API request waits up to two minutes and then gets a 503 (or 529), even
if another node is idle and could load the same model. LocalAI's distributed mode can
[hold replicas of a model](https://localai.io/docs/administration/distributed-mode/) on several nodes.

**Why it matters:** this is what having many nodes is for. Coding agents pointed at the cluster send bursts of
requests. It needs care so that a replica never evicts a model someone else needs, and it should stay inside the
existing download limit and removal rules.

### 3. Local (stdio) MCP servers (S for a documented bridge, M to L built in)

Outpost's connectors speak Streamable HTTP only. Many MCP servers are started as a local command, and Jan, LocalAI
and LM Studio run those directly.

**Why it matters:** it is the difference between "add this tool" and "first find a way to serve it over HTTPS". Running
arbitrary commands is a real security decision: it would have to run inside the exec sandbox on a node and keep no job
data there. A tested recipe for a stdio-to-HTTP bridge is the cheap first step.

### 4. MLX on Apple Silicon (S to measure, L to manage)

Ollama, LM Studio and exo use MLX on Macs. Outpost uses llama.cpp with Metal.

**Why it matters:** only if it is clearly faster on the Macs people actually own. Measure first: run an MLX server on
the M1 Mac mini, attach it with `outpost engine attach` (untested) and compare tokens per second. Build nothing unless
the gap is large.

### 5. A recipe for using the cluster away from home (S)

LM Link gives an encrypted route to your own machines from anywhere. LocalAI has added device pairing. Outpost has no
relay, and should not build one.

**Why it matters:** the web UI already works over a private VPN in principle, but no page walks through it. A tested
Tailscale or WireGuard recipe, including what to do about the self-signed certificate, covers the need.

### 6. Bring in models already downloaded by Ollama or LM Studio (S)

Outpost can adopt `.gguf` files found in its own model folders, and can read a network folder. It has nothing that
finds another tool's downloads. Ollama stores models under hashed names, so this needs its own reader.

**Why it matters:** it saves a new user tens of gigabytes of downloads on the first day. Low priority for an existing
cluster.

## Not worth copying

| Feature (who has it) | Why not |
| --- | --- |
| Desktop apps and installers (LM Studio, Jan, GPT4All, Ollama) | The web UI reaches every device, and one binary keeps updates and rollback simple. |
| Many inference backends, or a patched llama.cpp (LocalAI) | Each one is a large thing to keep working. llama.cpp, optional vLLM and attaching your own server cover it. |
| A database and message bus for the cluster (LocalAI needs PostgreSQL) | Breaks the single-binary rule. |
| Datacentre scheduling such as prefill and decode split or GPU slicing (GPUStack) | Built for racks of GPUs. llama.cpp's own work on this is already being watched. |
| Fast interconnect and topology-aware splitting (exo) | Needs Thunderbolt or special hardware. Running one model per node suits a mixed home cluster. |
| Text-to-speech, live voice, talking-head video (Ollama, LM Studio, LocalAI) | Not part of building software with a cluster. Read aloud and live voice were already turned down. |
| Chat-app bots, home widgets, hosted pages, add-on stores (LocalAI) | Scope creep, and plugins are [dropped](ROADMAP.md). Scheduled tasks, triggers, webhooks and ntfy cover the useful part. |
| Social or single sign-on, sharing groups, calendar sync (LocalAI, Open WebUI) | Team features. A home cluster needs the admin and user roles it has. |
| Built-in connectors for particular services (Bionic's Gmail and Drive) | MCP connectors with OAuth are the general answer. |
| Managing LoRA adapters | Little use for coding tasks. A load's extra arguments can pass one to llama.cpp if ever needed (untested). |
| An image editing endpoint, `/v1/images/edits` (LocalAI) | Wait until someone asks for it. |
| A model registry of its own (Ollama) | Hugging Face downloads and the built-in catalog already do the job. |

## Where Outpost is ahead

Among the pages read, none of the five tools describes all of these together: a plan you approve before anything runs,
subtasks written in parallel on several machines with peer review and test runs, one binary that updates and rolls back
a whole cluster from its own web page, no database, and encrypted per-chat caches on nodes. That combination is the
thing to protect; new features should not make it harder to install or update.

## Sources

Fetched or searched on 2026-12-22. Some are third-party summaries.

- Ollama: [December releases](https://releasebot.io/updates/ollama), [release history](https://aitoolchain.io/tools/ollama/),
  [FAQ](https://docs.ollama.com/faq), [importing models](https://docs.ollama.com/import), community cluster forks
  [borism/ollama-cluster](https://github.com/borism/ollama-cluster) and [shadoq/ollama-cluster](https://github.com/shadoq/ollama-cluster)
- LM Studio: [changelog](https://lmstudio.ai/changelog), [releases](https://releasebot.io/updates/lm-studio),
  [0.4.0 and llmster](https://lmstudio.ai/blog/0.4.0), [LM Link](https://lmstudio.ai/docs/lmlink),
  [LM Link FAQ](https://lmstudio.ai/docs/lmlink/basics/faq), [chat with documents](https://lmstudio.ai/docs/app/basics/rag)
- Jan: [changelog](https://www.jan.ai/changelog), [v0.8.7](https://www.jan.ai/changelog/2026-10-20-jan-v0.8.7),
  [MCP servers](https://docs.jan.ai/desktop/integrations/mcp-servers), [release history](https://aitoolchain.io/tools/jan/)
- LocalAI: [5.3.0](https://freedom.tech/posts/2026-12-18-localai-5-3-0/), [features](https://localai.io/docs/features/index.html),
  [MCP](https://localai.io/docs/features/mcp/), [distributed mode](https://localai.io/docs/administration/distributed-mode/),
  [documentation](https://localai.io/docs/index.print.html)
- GPT4All: [releases](https://github.com/nomic-ai/gpt4all/releases), [issue 3708](https://github.com/nomic-ai/gpt4all/issues/3708)
- Others: [exo](https://github.com/exo-explore/exo), [GPUStack](https://docs.gpustack.ai/latest/overview/),
  [Open WebUI 0.14.0](https://changelogs.us/open-webui/updates/v0.14.0/)

A few table entries rest on general knowledge rather than a page read for this snapshot: Ollama, LM Studio and LocalAI
loading a model on request; Ollama having web search and no sign-in; the OpenAI-style APIs of Jan and GPT4All; how the
desktop tools update; and the year of the last GPT4All release.
