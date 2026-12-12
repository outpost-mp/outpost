# Plan: nothing phones home on its own

Asked by the owner on 2026-12-12: stop models, and the programs that run them, from contacting anyone
on their own. His two conditions: one system-wide choice of **On**, **Off** or **Per chat**, and blocking
must never take away something an agent needs (web search, connectors, downloads, package installs).

"Phoning home" here means a connection nobody asked for: usage reporting, update checks, a model server
fetching a file by itself, or a program the model wrote opening its own connection. It does **not** mean
the things a person or an agent asks Outpost to do. Those go through Outpost's own code on the controller
and the node, not through the model program, which is why they can be kept while the rest is closed.

Local-only mode (Settings → Security) is the other, blunter switch: it closes *everything* outside the
network, asked for or not. This plan does not change it.

## What can make a connection today

| Program | What it could contact by itself | Today | After this plan |
| --- | --- | --- | --- |
| llama-server, llama-bench, ggml-rpc-server (llama.cpp) | No usage reporting exists. It downloads models when started with `-hf`, `--model-url`, `--docker-repo`, the `-default` presets; `--tools` and `--webui-mcp-proxy` open a tool runner and a web proxy. It fetches `http(s)` picture links found in a request. | Outpost always passes a local file and binds to 127.0.0.1; pictures are sent as data, never links. Extra arguments typed by an admin were passed through unchecked. | Step 1: started with `LLAMA_ARG_OFFLINE=1`; those extra arguments are refused. Step 2: cannot open outside connections at all. |
| Embedding, speech and picture servers | Same programs as above (llama-server, stable-diffusion.cpp's server). | 127.0.0.1 only. | Same as above. |
| vLLM | Usage statistics by default; Hugging Face Hub downloads and its telemetry; code shipped in a model repo (`trust_remote_code`). | Already off: `VLLM_NO_USAGE_STATS=1`, `DO_NOT_TRACK=1`, `HF_HUB_OFFLINE=1`; repos that need their own code are refused. | Step 1 adds the Hub telemetry, Ray and OpenTelemetry opt-outs. Step 2 as above. |
| Attached model servers (Strata, any OpenAI-compatible server) | Whatever that program does. | Outpost does not start it, so it cannot set its environment or confine it. | Unchanged, and said plainly in the docs and the attach dialog. |
| Chromium (the agent's browser) | Component updates, sync, metrics, safe-browsing and reliability reports. | `--disable-background-networking` only. | Step 1: the full set of quiet flags. |
| Commands a task runs (tests, builds, installs) | The tools' own telemetry and update checks (npm, pip, Next.js, .NET, Go, and so on), plus whatever the code does. | Network open on *basic* and *off* nodes; on *strict* open only for download commands. | Step 1: opt-out variables for the common tools. Step 2: follows the new setting (below). |
| A program the model writes in a chat (Run code) | Anything. | Network already closed wherever the node has a sandbox. | Unchanged. |
| Outpost itself | Update check (GitHub), model list and downloads (Hugging Face), llama.cpp and vLLM version checks, Claude/OpenRouter, web search, notifications, connectors. | All configured by the admin and listed in docs; Local-only mode stops them. | Unchanged: these are the owner's own requests. |
| Chat templates inside a model file | Run by llama.cpp's template engine, which has no network or file access. | Safe. | Unchanged. |

## Step 1: quiet by default (no setting, every platform)

Always on, because none of it can break a feature:

- Every model program gets `DO_NOT_TRACK=1`, `LLAMA_ARG_OFFLINE=1`, `HF_HUB_DISABLE_TELEMETRY=1`,
  `RAY_USAGE_STATS_ENABLED=0`, `OTEL_SDK_DISABLED=true` (`engineQuietEnv`, `cmd/outpost/node_quiet.go`).
  The llama.cpp one is an environment variable, not `--offline`, so an older build ignores it.
- The node refuses llama-server extra arguments that download or open a tool runner (`outboundArg`).
- Every command a task or chat runs gets the published opt-outs of common tools (`sandbox.QuietEnv`).
  A task's own environment still wins, so a project that wants its telemetry can have it.
- Chromium starts with the usual quiet flags.
- Tests: the environments carry the switches; a source scan fails when a new file starts a model program
  without them.

## Step 2: the setting (Settings → Security → "Programs contacting the internet on their own")

| | Off | On | Per chat |
| --- | --- | --- | --- |
| Step 1 opt-outs | yes | yes | yes |
| Model programs (llama-server, vLLM, picture/speech/embedding servers) | may connect out | **cannot connect outside this machine** (pooling ports between nodes stay open) | same as On: a model server is shared by every chat, so it cannot differ per chat |
| Commands the model runs in tasks | as the node's sandbox mode says | **network closed**, except package and source downloads (`go mod download`, `npm install`, `pip install`, `git clone`…) | each chat and project conversation has its own switch; new ones start blocked |
| Web search and reading pages | works | works | works |
| Connectors (MCP) | work | work | work |
| Model, llama.cpp and vLLM downloads you start | work | work | work |
| Claude and OpenRouter | work | work | work |
| Pooling, copying models between nodes | works | works | works |
| A script that itself calls a web address (for example "write a script that fetches this feed and run it") | works on basic/off nodes | **blocked** | works in a chat whose switch is off |

So the only thing a person can lose is the last row, and **Per chat** exists for exactly that: leave the
cluster blocked and open one chat that needs it.

How it is enforced:

- **Linux nodes:** the node starts the model program through the sandbox child it already has, with a
  network-only rule set: Landlock TCP rules (kernel 6.7+) allow listening on its own port and connecting
  only to the pooling ports; a seccomp filter refuses UDP and raw sockets (so no DNS either). No file or
  device rule is added, so the GPU is untouched. A node that cannot do this (older kernel) says so on the
  Nodes page and runs as today; it never refuses to load a model because of this setting.
- **Windows and macOS nodes:** not in the first build. Proposed next: an outbound Windows Firewall rule
  per engine program (loopback is exempt there), and `sandbox-exec` on macOS. Neither can be tested from
  the build machine, so they wait for a hand test.
- **Task commands:** the controller sends `Network: "deny"` for commands that are not downloads when the
  setting (or the chat's switch) blocks; the node's existing sandbox closes the network. On a node with no
  way to close it the command is refused with a plain message, as `deny` already does today.

Default: **Per chat** for new installs and for existing ones (chats start blocked). The lockdown of model
programs is skipped silently where the node cannot do it.

## Order of work

1. Step 1 (this PR).
2. Mockup of the setting, the per-chat switch and the Nodes page note; then the Linux lockdown and the
   setting, with one review of the finished diff before merge (it touches the sandbox and model start-up).
3. Windows Firewall and macOS rules, after a hand test.

## Not covered

- An attached server (Strata, others) is not started by Outpost and is not confined.
- DNS look-ups made by Outpost itself still go to the configured DNS server.
- Windows and macOS model programs are quiet (step 1) but not confined until step 3.

## What was built (step 2)

Built as planned, with these differences, most of them from the review of the finished diff:

- **Task commands are not touched.** The plan closed their network except for download commands. In
  practice builds and tests fetch dependencies as they run (`go test`, `cargo check`, a setup line that
  installs and then tests), so the default would have broken tasks, and a command that mixes an install
  with other code would have kept the network anyway. Their network stays with each node's sandbox mode
  (strict closes it for everything but download commands). The table above is out of date on that row.
- **Per chat governs Run code**: the **Internet for code** item in a chat's ＋ menu, shown once Run code is
  on, opens the network for programs the model runs in that chat. Without it, Run code has no network in
  any mode, as before.
- vLLM is **not** behind the network lock (its worker processes use loopback TCP ports Outpost does not
  know, and Landlock rules go by port, not address).
- The lock limits connecting, not listening, and its socket filter also refuses MPTCP, SCTP, SMC and
  amd64's x32 calls, which Landlock's TCP rules do not cover.
