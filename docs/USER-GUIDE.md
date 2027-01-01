# Outpost user guide

The full reference for running Outpost, split by topic. New here? Follow [Getting started](getting-started.md)
from the top: it takes you from nothing to a working cluster, step by step. The [README](../README.md) has the
short overview.

| Page | What is in it |
| --- | --- |
| [Getting started](getting-started.md) | Step by step from nothing to a first chat and task, with what you should see after each step |
| [Troubleshooting](troubleshooting.md) | Where the logs are, and what to do when the install, a node, a model or a first chat does not work |
| [Installing and first run](install.md) | Every install option for the controller and nodes, Windows and macOS details, the tray icon, the setup wizard, letting nodes run commands, model folders on the network |
| [Docker, Compose and Unraid](containers.md) | The container image for the controller and for nodes, graphics cards, limits, updating by image |
| [Installing at first boot](first-boot.md) | cloud-init files for machines made by Proxmox, Terraform or a cloud provider |
| [Models: picking, adding and loading](models.md) | Which model fits which machine, the Models page, Pick best, the Load dialog, how models reach nodes |
| [Using tasks](using-tasks.md) | The web UI, working with tasks, agent mode, saved and scheduled tasks, projects, attachments and git |
| [Work on your own repository](own-repository.md) | Linking a git repository: the token and its permissions, the test command, tasks, pull requests, checks, merging, and the usual failures |
| [Using your cluster away from home](remote-access.md) | Tailscale or WireGuard, without putting the controller on the internet |
| [Moving the controller](moving.md) | A new machine, address or port, an older backup, the old controller, certificates that expire |
| [Nodes working together](cluster.md) | Peer review, benchmarks and routing, best of N, memory pooling, labels, working hours, Wake-on-LAN |
| [Chat, the API and cloud planners](chat-and-api.md) | Chat, skills, the OpenAI-compatible API, Claude and OpenRouter, the spending cap, the Usage page and monthly cap |
| [Import from other apps](import.md) | Bringing chats, memory, instructions, projects and skills over from Claude, ChatGPT, Gemini and others |
| [Image generation](images-generation.md) | stable-diffusion.cpp on nodes, the image models, results and their retention, the API |
| [3D models](3d-models.md) | The New 3D model page: a chat model writes OpenSCAD, a node renders STL, parameters, the viewer |
| [Updating, security and operations](operations.md) | Updates and rollback, passwords, sign-in security, backups, notifications, where files live, logs, diagnostics |
| [Integration recipes](integrations.md) | Open WebUI, LiteLLM, n8n, Home Assistant, Hermes Agent and OpenClaw with the cluster, Hermes and OpenClaw installed by Outpost, and MCP servers that run as a program |
| [Users and permissions](users.md) | Admins and users, adding someone with a one-time link, disabling, the activity list, resetting a password |
| [Who can do what](access.md) | What each kind of caller may do: accounts, project members, API tokens, links, nodes, MCP; the table a test holds the code to |
| [Security notes](security.md) | Who can reach what, what the multi-user gate rests on, known gaps |
| [Threat model](threat-model.md) | What is protected, from whom, what holds each boundary, accepted risks |
| [Known limits](known-limits.md) | What is not done yet and what is untested |

**More documentation:** [SECURITY.md](../SECURITY.md) (threat model, protections, known limits, reporting) ·
[BUILDING.md](BUILDING.md) (verify downloads, build from source) ·
[BENCHMARK.md](BENCHMARK.md) (measure node speed over time) ·
[ARCHITECTURE.md](ARCHITECTURE.md) (data folders, connection, task lifecycle) ·
[ROADMAP.md](ROADMAP.md) (roadmap and feature list: what was built, proposed and dropped) · [testing/README.md](../testing/README.md)

## License

Outpost is free software under the GNU Affero General Public License v3.0 only (SPDX:
`AGPL-3.0-only`); the full text is in `LICENSE`. Copyright (C) 2026 outpost-mp. Because the web UI
is a network service, section 13 applies: the sidebar and the sign-in page link to the source code
(the tag of the running version) and to `/licenses`, which shows the license and the third-party notices.
`outpost licenses` prints the same text. Licences of everything Outpost vendors, bundles or downloads are in
`THIRD_PARTY_NOTICES.txt` (regenerate with `sh scripts/gen_notices.sh` after `go mod vendor`); `LICENSE` and the
notices are also in the release zip. This is not legal advice.

## Third-party code inside the binary

Linux x86-64 builds include `libgomp.so.1`, and Linux x86-64 and arm64 builds `libatomic.so.1`, from GCC (GPLv3 with the GCC Runtime Library Exception),
unmodified, from Debian's `libgomp1` and `libatomic1` packages; their license is in `bundled/LICENSE-libgomp.txt` (also in `THIRD_PARTY_NOTICES.txt`) and their
source is available from Debian (`apt source gcc`). Outpost writes them to disk only on machines that
lack them.

## Building and verifying

Release binaries are not code-signed, but their checksums are signed; how to check both, how to build from source
(`sh build.sh` or `.\build.ps1`, Go only, no network needed) and how to install your own build are in
[docs/BUILDING.md](BUILDING.md).
