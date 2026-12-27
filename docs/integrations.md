# Integration recipes

Short recipes for wiring Outpost into tools people already run: Open WebUI, LiteLLM, n8n and Home Assistant, and for using MCP servers that run as a local program. They use only what Outpost already has: the OpenAI-compatible API, the Ollama API, saved-task run addresses and the notification webhook (see [Chat, the API and cloud planners](chat-and-api.md) and [Operations](operations.md#notifications)). Nothing here needs a change on the cluster.

**Before you start.**
- Make an API token under Settings → Security and tokens → API tokens. **Chat only** is right for anything that just asks a model questions; use **Run saved tasks** for a script that starts a saved task. Make one token per tool, so you can revoke one without touching the others.
- The examples use `https://192.0.2.10:8443` for the controller and `<token>` for the token. Replace them with your own.
- The controller's certificate is self-signed unless you installed your own. Tools running in Docker or on another machine must trust it, or be told to skip verification for this one host. Each recipe says where. Installing your own certificate is the cleaner fix ([Sign-in security](operations.md#sign-in-security-api-tokens-certificate-and-backups)).
- Use model `auto` unless you want one model; `GET /v1/models` lists the names, and a library model that is not loaded yet is [loaded for the request](chat-and-api.md#models-by-name).

**None of these have been tried against the real tools**, except the MCP bridge near the end. The Outpost side of each recipe (the endpoints) is tested; the menus and settings names of the other programs are written from their documentation and may differ in your version. Home Assistant in particular cannot be tested from the build machine.

## Open WebUI

Open WebUI talks to any OpenAI-compatible server.

1. Admin Settings → Connections → OpenAI API → add a connection.
2. URL `https://192.0.2.10:8443/v1`, key `<token>`.
3. Save. The model list should show `auto` and the loaded models.

If Open WebUI runs in Docker and refuses the certificate, mount your CA certificate into the container, or put the controller's certificate behind a name it trusts. Open WebUI's own web-search and document features stay separate from Outpost's.

## LiteLLM

Use LiteLLM when you want one gateway in front of Outpost and cloud models, with fallbacks.

```yaml
model_list:
  - model_name: outpost
    litellm_params:
      model: openai/auto            # "openai/" means: speak the OpenAI API to api_base
      api_base: https://192.0.2.10:8443/v1
      api_key: <token>
```

Self-signed certificate: set `ssl_verify: false` under `litellm_settings` for a test, or point the `SSL_CERT_FILE` environment variable at a bundle that contains the controller's certificate. A fallback list that names `outpost` first and a cloud model second keeps a request working when every node is busy (Outpost answers `503` after waiting 2 minutes for a free slot).

## n8n

Two ways, both without a community node.

- **AI nodes.** Add an *OpenAI Chat Model* credential: API key `<token>`, base URL `https://192.0.2.10:8443/v1`. Choose the model `auto` by typing it in (the model list may not load). Any AI Agent or Basic LLM Chain node can then use it.
- **Plain HTTP.** An *HTTP Request* node: POST `https://192.0.2.10:8443/v1/chat/completions`, header `Authorization: Bearer <token>`, JSON body `{"model":"auto","messages":[{"role":"user","content":"..."}]}`. Read `choices[0].message.content` from the answer.
- **Start a saved task** (a headless one, see [Tasks](using-tasks.md)) with an HTTP Request node: POST `https://192.0.2.10:8443/api/templates/<id>/run` with a **Run saved tasks** token, then poll `.../status` until it says `done` or `failed`.
- **Hear from Outpost.** Set the notification webhook (Settings → Display and alerts → Notifications) to an n8n *Webhook* node's production URL. Outpost posts JSON with `event`, `title`, `message`, `task_id`, `url` and `time`.

For a self-signed certificate, n8n's HTTP Request node has an *Ignore SSL Issues* option; the OpenAI credential has no such option, so for the AI nodes install a certificate n8n trusts (or set `NODE_EXTRA_CA_CERTS` for the n8n process).

## Home Assistant

Two things work today, one is a best guess.

**Notifications from Outpost into Home Assistant (works with any version).** Create an automation with a *Webhook* trigger, copy its URL, and paste it as Outpost's notification webhook. The payload fields (`event`, `title`, `message`, `task_id`, `url`) are available as `trigger.json`. Use it to announce a finished task on a speaker or phone.

**Start a saved task from Home Assistant.** Add a `rest_command` that POSTs to `https://192.0.2.10:8443/api/templates/<id>/run` with the header `Authorization: Bearer <token>` (a **Run saved tasks** token), then call it from any automation. Set `verify_ssl: false` on the command if the certificate is self-signed.

**Use the cluster as the voice assistant's brain (best guess).** Home Assistant's own *OpenAI Conversation* integration may not let you change the server address; the HACS integration *Extended OpenAI Conversation* does take a base URL and an API key, so give it `https://192.0.2.10:8443/v1`, the token and the model `auto`. The built-in *Ollama* integration asks for a server URL: try `https://192.0.2.10:8443/ollama`, which is Outpost's Ollama-compatible address. Whether Home Assistant accepts a path in that URL, and whether it talks to a self-signed certificate, is **not verified**. Small local models are slow to answer a voice request on a CPU-only node, so check the speed of the loaded model first. Tool calling for controlling devices needs a model that handles tools well.

## MCP servers that run as a program

Many MCP servers are not at a web address: their setup text starts a program, such as `npx some-mcp-server` or `uvx some-mcp-server`. Outpost's [connectors](chat-and-api.md#connectors-mcp-servers-in-chat) take an address, so either let Outpost [run the program on a Linux node](chat-and-api.md#programs-as-connectors), sealed off from that machine, or put a bridge in front of the program yourself. A bridge is the way for a program that needs your files or must remember things, and for a cluster without a node that can seal programs off. This recipe uses [Supergateway](https://github.com/supercorp-ai/supergateway) (MIT, needs Node.js).

**The program gets every right of the account that starts it:** your files, your network, your other programs. Run only servers you trust, on a machine without anything precious, and not on the controller, which holds the cluster's secrets. A separate virtual machine is best.

On the machine that will run the server (Linux or macOS):

```sh
openssl rand -hex 32 > ~/mcp-bridge.key && chmod 600 ~/mcp-bridge.key
npx -y supergateway@4.5.0 \
  --stdio "npx -y some-mcp-server@1.2.3" \
  --outputTransport streamableHttp \
  --host 192.0.2.20 --port 8931 \
  --apiKeyFile ~/mcp-bridge.key \
  --logLevel none
```

- **`--host`** is this machine's own address. Without it the bridge listens on every network the machine has.
- **`--apiKeyFile`** makes it ask for the key. Without a key anyone on your network can use the tools.
- **`--logLevel none`** matters: the default log writes out every question and answer.
- **Name an exact version** (`@1.2.3`). Without one, `npx` may start a newer version that nobody has looked at.
- A server that needs its own key reads it from the environment: set it in the same terminal first (`export SOME_API_KEY=…`), not in the command, which other accounts on the machine can see.
- `--tools name` (repeat it) offers only the tools you name.

Then, in Outpost: **Settings → Connections → Connectors → Add a connector**, address `http://192.0.2.20:8931/mcp`, header name `Authorization`, header value `Bearer ` followed by the key in the file. Each tool asks first until you set it otherwise.

**The connection is not encrypted** (Outpost shows a warning), so the key and everything the tools see cross your network readable. Keep it to a network you trust, let only the controller through the machine's firewall, or put a reverse proxy with a certificate in front.

By default the bridge starts the program again for every connection. A server that must remember something between calls needs `--stateful`. The bridge stops when the terminal closes; to keep it, run it as a service of your own.

**Tried on 2026-12-22** with Supergateway 4.5.0 and a small test server on one Linux machine: Outpost listed its tool with the right key and was refused with a wrong one. Not tried: `--stateful`, a tool call from a chat, two machines, macOS, Windows, and any published MCP server.

## Hermes Agent

[Hermes Agent](https://github.com/NousResearch/hermes-agent) (Nous Research) can run on your cluster's models: it runs on your own machine, and the thinking happens on your nodes.

**1. Load a model with at least 64K context.** Hermes refuses anything smaller, and most models in the library start with 4K to 32K. On the **Nodes** page choose **Load model…**, pick a model that is trained for tools, and set **Context size** to 65,536 or more. From a terminal:

```sh
outpost models load MODEL --node NODE --ctx 65536
```

A larger context needs more memory on the node; the Load dialog shows how much.

**2. Make a token.** **Settings → Security and tokens**, name it `hermes`, choose **Chat only**, create, copy.

**3. Start Hermes through Outpost**, on the machine that has Hermes and the `outpost` program:

```sh
export OUTPOST_CONTROLLER=https://controller.example.local:8443
export OUTPOST_CHAT_TOKEN=YOUR-TOKEN
outpost launch hermes --local --trust      # --trust only the first time, for a controller with its own certificate
```

That is all: launch gives Hermes the address, the token, the certificate and the context size. This Hermes has a home of its own in your user config folder (`outpost/hermes/`), with its own memory, skills and sessions. Your `~/.hermes` is not touched, so a plain `hermes` is as before. `--model NAME` picks a loaded model instead of `auto`, and Hermes's own arguments go after `--` (`outpost launch hermes --local -- chat -q "hello"`). It stops with the reason if the model's context is under 64,000. See [outpost launch](chat-and-api.md#start-a-coding-tool-on-the-cluster-outpost-launch) for how it works.

To keep your own model and memory and only hand work to the cluster, add the cluster's [MCP server](chat-and-api.md#connect-an-agent-hermes-aider-open-webui-and-others) to your own Hermes instead; there is no launch mode for that.

### By hand instead

For Hermes without the `outpost` program, to keep your own memory and skills, for a gateway running as a service, or to make the cluster Hermes's own default.

**Get the controller's certificate** (skip this if you installed your own trusted one). On the machine that runs Hermes:

```sh
openssl s_client -connect controller.example.local:8443 </dev/null 2>/dev/null | openssl x509 > ~/.hermes/outpost.crt
```

This takes the certificate from whatever answers at that address, so compare it once with `openssl x509 -noout -fingerprint -sha256 -in ~/.hermes/outpost.crt` against the controller's own `tls.crt` if you do not trust the network in between.

**Point Hermes at the cluster** in `~/.hermes/config.yaml`:

```yaml
model:
  provider: custom:outpost
  default: auto
providers:
  outpost:
    api: https://controller.example.local:8443/v1
    api_key: YOUR-TOKEN
    ssl_ca_cert: /home/you/.hermes/outpost.crt
    default_model: auto
```

Then run `hermes`. `auto` uses whatever is loaded; a model's name instead of `auto` picks that one.

**What to expect**

- **The first answer of a session is the slowest.** Hermes sends about 10,000 tokens of instructions and tool descriptions before your question. Later turns reuse what the model has read.
- **A small model on a CPU is slow.** On the test machine (4 CPU cores, Qwen3.5 2B) the first answer took over 3 minutes and later tool steps 30 to 60 seconds. One answer may take up to an hour. An answer also stops at 4,096 tokens, and Hermes then asks for the rest by itself; the long test answer took 34 minutes to reach that.
- **Load the model before you start Hermes.** (`outpost launch` checks this for you.) A request that names a model which is not loaded does load it, but with the library's context size. Hermes then refuses it as too small (on screen it may only say "This conversation has grown too long"; `~/.hermes/logs/agent.log` has the reason). With `auto` and nothing loaded, Hermes cannot know the size in advance, and the first request can fail.
- **"Context window … below the minimum 64,000"** or **"grown too long"** on your first message means step 1: load the model again with a larger context.
- **Unused models may be changed.** If requests or chats load other models on the same node, check the context again after it comes back.

**Tried on 2026-12-27** with Hermes Agent from its main branch (commit `95e707d`), one Linux machine, a real llama.cpp and Qwen3.5 2B: a plain question, a task of four tool steps (write a file, run a command, read it back), a long answer, and a model named while it was not loaded. Not tried: Windows, macOS, a GPU, the chat platforms Hermes connects to (Telegram and the rest), its interactive setup, or pictures. `outpost launch hermes --local` was tried the same day with Hermes 0.19.0 and its main branch (commit `95dbb62`) on the test rig's stand-in model: a first run, a one-off and a chat message. Not tried with it: a real model, Windows or macOS.

## Other tools

Anything that speaks the OpenAI, Anthropic or Ollama API works the same way; see [The Anthropic and Ollama APIs](chat-and-api.md#the-anthropic-and-ollama-apis) and [Connect an agent](chat-and-api.md#connect-an-agent-hermes-aider-open-webui-and-others). Browser-based tools need their origin listed under *Connect a tool* (CORS).
